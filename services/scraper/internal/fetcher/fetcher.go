// Package fetcher provides an HTTP client for retrieving web pages with timeouts,
// size bounds, and content-type verification.
package fetcher

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"

	"github.com/umutto/birdwatcher/services/scraper/internal/config"
)

const (
	userAgent            = "Birdwatcher/1.0 (+https://github.com/umutto/birdwatcher)"
	defaultDialTimeout   = 30 * time.Second
	defaultDialKeepAlive = 30 * time.Second
)

// cgnatPrefix is the RFC 6598 shared address space (100.64.0.0/10), not covered by netip.Addr.IsPrivate.
var cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")

// ErrPermanent indicates a fetch failure that will not succeed on retry.
var ErrPermanent = errors.New("permanent fetch error")

// Fetcher retrieves HTML pages over HTTP.
type Fetcher struct {
	client       *http.Client
	maxBodyBytes int32
}

// New creates an initialized Fetcher that rejects connections to non-public IP addresses.
func New(cfg config.ScrapeConfig) *Fetcher {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	dialer := &net.Dialer{
		Timeout:   defaultDialTimeout,
		KeepAlive: defaultDialKeepAlive,
		Control:   rejectNonPublicAddr,
	}
	transport.DialContext = dialer.DialContext

	return &Fetcher{
		client: &http.Client{
			Timeout:   cfg.Timeout,
			Transport: transport,
		},
		maxBodyBytes: cfg.MaxBodyBytes,
	}
}

// Fetch downloads the HTML document at targetURL, enforcing timeouts, size limits,
// and verifying that the response is an HTML document.
func (f *Fetcher) Fetch(ctx context.Context, targetURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w: %w", ErrPermanent, err)
	}

	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml")

	resp, err := f.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("execute request: %w", err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &StatusError{StatusCode: resp.StatusCode}
	}

	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if mediaType != "text/html" && mediaType != "application/xhtml+xml" {
		return nil, fmt.Errorf("unsupported content type %q: %w", mediaType, ErrPermanent)
	}

	limitedReader := io.LimitReader(resp.Body, int64(f.maxBodyBytes))
	body, err := io.ReadAll(limitedReader)
	if err != nil {
		return nil, fmt.Errorf("read response body: %w", err)
	}

	return body, nil
}

// StatusError represents an unexpected HTTP response status code.
type StatusError struct {
	StatusCode int
}

// Error returns a formatted description of the unexpected HTTP status code.
func (e *StatusError) Error() string {
	return fmt.Sprintf("unexpected status code: %d", e.StatusCode)
}

// Unwrap returns ErrPermanent for non-retryable 4xx status codes.
func (e *StatusError) Unwrap() error {
	if e.StatusCode >= 400 && e.StatusCode < 500 &&
		e.StatusCode != http.StatusRequestTimeout &&
		e.StatusCode != http.StatusTooManyRequests {
		return ErrPermanent
	}
	return nil
}

// rejectNonPublicAddr blocks TCP dials to non-public IP addresses after DNS resolution
// and before the socket connects, preventing SSRF via private IPs, redirects, or DNS rebinding.
func rejectNonPublicAddr(_, address string, _ syscall.RawConn) error {
	addrPort, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("parse dial address %q: %w: %w", address, ErrPermanent, err)
	}
	if !isPublicAddr(addrPort.Addr()) {
		return fmt.Errorf("blocked non-public address %s: %w", addrPort.Addr(), ErrPermanent)
	}
	return nil
}

// isPublicAddr reports whether ip is a publicly routable unicast address.
func isPublicAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsGlobalUnicast() && ip.Zone() == "" && !ip.IsPrivate() && !cgnatPrefix.Contains(ip)
}
