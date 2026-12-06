package fetcher_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/umutto/birdwatcher/services/scraper/internal/config"
	"github.com/umutto/birdwatcher/services/scraper/internal/fetcher"
)

func TestFetcher_Fetch(t *testing.T) {
	t.Parallel()

	t.Run("successful fetch with headers verified", func(t *testing.T) {
		t.Parallel()

		const expectedBody = "<html><body><h1>Bald Eagle</h1></body></html>"
		var receivedUserAgent string
		var receivedAccept string

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			receivedUserAgent = r.Header.Get("User-Agent")
			receivedAccept = r.Header.Get("Accept")

			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(expectedBody))
		}))
		defer server.Close()

		f := fetcher.New(config.ScrapeConfig{
			Timeout:      2 * time.Second,
			MaxBodyBytes: 1024 * 1024,
		})
		f.SetDialControl(nil)

		body, err := f.Fetch(context.Background(), server.URL)
		if err != nil {
			t.Fatalf("Fetch() unexpected error: %v", err)
		}

		if string(body) != expectedBody {
			t.Errorf("Fetch() body = %q, want %q", string(body), expectedBody)
		}
		if !strings.HasPrefix(receivedUserAgent, "Birdwatcher") {
			t.Errorf("User-Agent header = %q, want prefix 'Birdwatcher'", receivedUserAgent)
		}
		if !strings.Contains(receivedAccept, "text/html") {
			t.Errorf("Accept header = %q, want contains 'text/html'", receivedAccept)
		}
	})

	t.Run("classifies non-2xx status codes", func(t *testing.T) {
		t.Parallel()

		tests := []struct {
			name          string
			statusCode    int
			wantPermanent bool
		}{
			{name: "404 is permanent", statusCode: http.StatusNotFound, wantPermanent: true},
			{name: "408 is transient", statusCode: http.StatusRequestTimeout, wantPermanent: false},
			{name: "429 is transient", statusCode: http.StatusTooManyRequests, wantPermanent: false},
			{name: "500 is transient", statusCode: http.StatusInternalServerError, wantPermanent: false},
			{name: "503 is transient", statusCode: http.StatusServiceUnavailable, wantPermanent: false},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()

				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(tt.statusCode)
				}))
				defer server.Close()

				f := fetcher.New(config.ScrapeConfig{
					Timeout:      2 * time.Second,
					MaxBodyBytes: 1024,
				})
				f.SetDialControl(nil)

				_, err := f.Fetch(context.Background(), server.URL)
				if err == nil {
					t.Fatalf("Fetch() expected error for %d status, got nil", tt.statusCode)
				}

				statusErr, ok := errors.AsType[*fetcher.StatusError](err)
				if !ok {
					t.Fatalf("Fetch() error = %T, want *fetcher.StatusError", err)
				}
				if statusErr.StatusCode != tt.statusCode {
					t.Errorf("StatusCode = %d, want %d", statusErr.StatusCode, tt.statusCode)
				}
				if got := errors.Is(err, fetcher.ErrPermanent); got != tt.wantPermanent {
					t.Errorf("errors.Is(ErrPermanent) = %v, want %v", got, tt.wantPermanent)
				}
			})
		}
	})

	t.Run("rejects unsupported content type as permanent", func(t *testing.T) {
		t.Parallel()

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/pdf")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("%PDF-1.4..."))
		}))
		defer server.Close()

		f := fetcher.New(config.ScrapeConfig{
			Timeout:      2 * time.Second,
			MaxBodyBytes: 1024,
		})
		f.SetDialControl(nil)

		_, err := f.Fetch(context.Background(), server.URL)
		if !errors.Is(err, fetcher.ErrPermanent) {
			t.Fatalf("Fetch() error = %v, want wrapping ErrPermanent", err)
		}
	})

	t.Run("marks invalid request url as permanent", func(t *testing.T) {
		t.Parallel()

		f := fetcher.New(config.ScrapeConfig{
			Timeout:      2 * time.Second,
			MaxBodyBytes: 1024,
		})
		f.SetDialControl(nil)

		_, err := f.Fetch(context.Background(), "://invalid-url")
		if !errors.Is(err, fetcher.ErrPermanent) {
			t.Fatalf("Fetch() error = %v, want wrapping ErrPermanent", err)
		}
	})

	t.Run("enforces max body bytes limit", func(t *testing.T) {
		t.Parallel()

		const maxBytes = 50
		largePayload := strings.Repeat("A", 200)

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(largePayload))
		}))
		defer server.Close()

		f := fetcher.New(config.ScrapeConfig{
			Timeout:      2 * time.Second,
			MaxBodyBytes: maxBytes,
		})
		f.SetDialControl(nil)

		body, err := f.Fetch(context.Background(), server.URL)
		if err != nil {
			t.Fatalf("Fetch() unexpected error: %v", err)
		}

		if len(body) != maxBytes {
			t.Errorf("Fetch() body length = %d, want capped at %d", len(body), maxBytes)
		}
	})

	t.Run("respects context cancellation", func(t *testing.T) {
		t.Parallel()

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(100 * time.Millisecond)
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusOK)
		}))
		defer server.Close()

		f := fetcher.New(config.ScrapeConfig{
			Timeout:      2 * time.Second,
			MaxBodyBytes: 1024,
		})
		f.SetDialControl(nil)

		ctx, cancel := context.WithCancel(context.Background())
		cancel() // Cancel immediately

		_, err := f.Fetch(ctx, server.URL)
		if err == nil {
			t.Fatal("Fetch() expected context error, got nil")
		}
	})

	t.Run("blocks non-public dial targets as permanent", func(t *testing.T) {
		t.Parallel()

		var hits atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusOK)
		}))
		defer server.Close()

		f := fetcher.New(config.ScrapeConfig{
			Timeout:      2 * time.Second,
			MaxBodyBytes: 1024,
		})

		_, err := f.Fetch(context.Background(), server.URL)
		if !errors.Is(err, fetcher.ErrPermanent) {
			t.Fatalf("Fetch() error = %v, want wrapping ErrPermanent", err)
		}
		if hits.Load() != 0 {
			t.Errorf("blocked server received %d requests, want 0", hits.Load())
		}
	})

	t.Run("blocks redirect to non-public target as permanent", func(t *testing.T) {
		t.Parallel()

		var internalHits atomic.Int32
		internalServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			internalHits.Add(1)
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusOK)
		}))
		defer internalServer.Close()

		redirectServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, internalServer.URL, http.StatusFound)
		}))
		defer redirectServer.Close()

		allowedAddr := redirectServer.Listener.Addr().String()
		f := fetcher.New(config.ScrapeConfig{
			Timeout:      2 * time.Second,
			MaxBodyBytes: 1024,
		})
		f.SetDialControl(func(network, address string, c syscall.RawConn) error {
			if address == allowedAddr {
				return nil
			}
			return fetcher.RejectNonPublicAddr(network, address, c)
		})

		_, err := f.Fetch(context.Background(), redirectServer.URL)
		if !errors.Is(err, fetcher.ErrPermanent) {
			t.Fatalf("Fetch() error = %v, want wrapping ErrPermanent", err)
		}
		if internalHits.Load() != 0 {
			t.Errorf("internal server received %d requests, want 0", internalHits.Load())
		}
	})
}

func TestRejectNonPublicAddr(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		address string
		wantErr bool
	}{
		{name: "public ipv4", address: "93.184.216.34:443", wantErr: false},
		{name: "public ipv6", address: "[2606:2800:220:1:248:1893:25c8:1946]:443", wantErr: false},
		{name: "ipv4 loopback", address: "127.0.0.1:80", wantErr: true},
		{name: "ipv4 private 10/8", address: "10.0.0.5:8080", wantErr: true},
		{name: "ipv4 private 172.16/12", address: "172.16.0.1:80", wantErr: true},
		{name: "ipv4 private 192.168/16", address: "192.168.1.1:80", wantErr: true},
		{name: "ipv4 link-local metadata", address: "169.254.169.254:80", wantErr: true},
		{name: "ipv4 cgnat", address: "100.64.0.1:80", wantErr: true},
		{name: "ipv4 unspecified", address: "0.0.0.0:80", wantErr: true},
		{name: "ipv6 loopback", address: "[::1]:8080", wantErr: true},
		{name: "ipv6 unique local", address: "[fc00::1]:80", wantErr: true},
		{name: "ipv6 link-local", address: "[fe80::1]:80", wantErr: true},
		{name: "ipv4-mapped ipv6 loopback", address: "[::ffff:127.0.0.1]:80", wantErr: true},
		{name: "malformed address", address: "not-an-addr", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := fetcher.RejectNonPublicAddr("tcp4", tt.address, nil)
			if (err != nil) != tt.wantErr {
				t.Fatalf("RejectNonPublicAddr(%q) error = %v, wantErr %v", tt.address, err, tt.wantErr)
			}
			if tt.wantErr && !errors.Is(err, fetcher.ErrPermanent) {
				t.Errorf("RejectNonPublicAddr(%q) error = %v, want wrapping ErrPermanent", tt.address, err)
			}
		})
	}
}
