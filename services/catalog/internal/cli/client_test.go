package cli_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"uuid"

	"github.com/umutto/birdwatcher/services/catalog/internal/cli"
)

func TestClient_ListCrawls(t *testing.T) {
	t.Parallel()

	t.Run("fetches paginated crawls and sends standard headers", func(t *testing.T) {
		t.Parallel()

		crawlID := uuid.New().String()
		var gotMethod, gotPath, gotLimit, gotOffset, gotUA, gotAccept string

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotMethod = r.Method
			gotPath = r.URL.Path
			gotLimit = r.URL.Query().Get("limit")
			gotOffset = r.URL.Query().Get("offset")
			gotUA = r.Header.Get("User-Agent")
			gotAccept = r.Header.Get("Accept")

			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"id":"` + crawlID + `","target_url":"https://audubon.org","state":"running","pages_crawled_count":12,"unique_species_count":4}]`))
		}))
		defer srv.Close()

		client, err := cli.NewClient(srv.URL, "", "1.2.3")
		if err != nil {
			t.Fatalf("NewClient() error = %v", err)
		}

		crawls, err := client.ListCrawls(t.Context(), 6, 5)
		if err != nil {
			t.Fatalf("ListCrawls() error = %v", err)
		}

		if gotMethod != http.MethodGet || gotPath != "/api/v1/crawls" {
			t.Errorf("request = %s %s, want GET /api/v1/crawls", gotMethod, gotPath)
		}
		if gotLimit != "6" || gotOffset != "5" {
			t.Errorf("query limit=%q offset=%q, want 6 and 5", gotLimit, gotOffset)
		}
		if gotUA != "birdwatcher-cli/1.2.3" {
			t.Errorf("User-Agent = %q, want %q", gotUA, "birdwatcher-cli/1.2.3")
		}
		if gotAccept != "application/json" {
			t.Errorf("Accept = %q, want %q", gotAccept, "application/json")
		}
		if len(crawls) != 1 {
			t.Fatalf("len(crawls) = %d, want 1", len(crawls))
		}
		if crawls[0].ID != crawlID || crawls[0].PagesCrawledCount != 12 || crawls[0].UniqueSpeciesCount != 4 || !crawls[0].IsActive() {
			t.Errorf("crawls[0] = %+v, unexpected fields", crawls[0])
		}
	})

	t.Run("rejects invalid pagination arguments", func(t *testing.T) {
		t.Parallel()

		client, err := cli.NewClient("http://localhost:8080", "", "")
		if err != nil {
			t.Fatalf("NewClient() error = %v", err)
		}

		if _, err := client.ListCrawls(t.Context(), 0, 0); err == nil {
			t.Errorf("ListCrawls(0, 0) = nil, want error")
		}
		if _, err := client.ListCrawls(t.Context(), 5, -1); err == nil {
			t.Errorf("ListCrawls(5, -1) = nil, want error")
		}
	})
}

func TestClient_CreateCrawl(t *testing.T) {
	t.Parallel()

	t.Run("normalizes target url and returns created crawl", func(t *testing.T) {
		t.Parallel()

		crawlID := uuid.New().String()
		var gotTargetURL, gotContentType string

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/api/v1/crawls" {
				t.Errorf("request = %s %s, want POST /api/v1/crawls", r.Method, r.URL.Path)
			}
			gotContentType = r.Header.Get("Content-Type")

			var body struct {
				TargetURL string `json:"target_url"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode request body: %v", err)
			}
			gotTargetURL = body.TargetURL

			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"` + crawlID + `","target_url":"` + body.TargetURL + `","state":"running"}`))
		}))
		defer srv.Close()

		client, err := cli.NewClient(srv.URL, "", "")
		if err != nil {
			t.Fatalf("NewClient() error = %v", err)
		}

		crawl, err := client.CreateCrawl(t.Context(), "www.allaboutbirds.org/guide")
		if err != nil {
			t.Fatalf("CreateCrawl() error = %v", err)
		}

		if gotContentType != "application/json" {
			t.Errorf("Content-Type = %q, want %q", gotContentType, "application/json")
		}
		if gotTargetURL != "https://www.allaboutbirds.org/guide" {
			t.Errorf("sent target_url = %q, want %q", gotTargetURL, "https://www.allaboutbirds.org/guide")
		}
		if crawl.ID != crawlID || crawl.State != cli.CrawlStateRunning {
			t.Errorf("CreateCrawl() = %+v, want id %q and state running", crawl, crawlID)
		}
	})
}

func TestClient_DeleteCrawl(t *testing.T) {
	t.Parallel()

	t.Run("sends bearer token and succeeds on 204", func(t *testing.T) {
		t.Parallel()

		crawlID := uuid.New().String()
		var gotMethod, gotPath, gotAuth string

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotMethod = r.Method
			gotPath = r.URL.Path
			gotAuth = r.Header.Get("Authorization")
			w.WriteHeader(http.StatusNoContent)
		}))
		defer srv.Close()

		client, err := cli.NewClient(srv.URL, " secret-key ", "")
		if err != nil {
			t.Fatalf("NewClient() error = %v", err)
		}

		if err := client.DeleteCrawl(t.Context(), crawlID); err != nil {
			t.Fatalf("DeleteCrawl() error = %v", err)
		}

		if gotMethod != http.MethodDelete || gotPath != "/api/v1/crawls/"+crawlID {
			t.Errorf("request = %s %s, want DELETE /api/v1/crawls/%s", gotMethod, gotPath, crawlID)
		}
		if gotAuth != "Bearer secret-key" {
			t.Errorf("Authorization = %q, want %q", gotAuth, "Bearer secret-key")
		}
	})

	t.Run("rejects invalid crawl id before sending request", func(t *testing.T) {
		t.Parallel()

		client, err := cli.NewClient("http://localhost:8080", "secret", "")
		if err != nil {
			t.Fatalf("NewClient() error = %v", err)
		}

		if err := client.DeleteCrawl(t.Context(), "not-a-uuid"); err == nil {
			t.Errorf("DeleteCrawl(invalid id) = nil, want error")
		}
	})
}

func TestClient_APIErrors(t *testing.T) {
	t.Parallel()

	crawlID := uuid.New().String()

	tests := []struct {
		name         string
		statusCode   int
		body         string
		wantSentinel error
		wantMessage  string
	}{
		{
			name:         "400 maps to ErrBadRequest",
			statusCode:   http.StatusBadRequest,
			body:         `{"error":"invalid crawl id"}`,
			wantSentinel: cli.ErrBadRequest,
			wantMessage:  "invalid crawl id",
		},
		{
			name:         "401 maps to ErrUnauthorized",
			statusCode:   http.StatusUnauthorized,
			body:         `{"error":"unauthorized"}`,
			wantSentinel: cli.ErrUnauthorized,
			wantMessage:  "unauthorized",
		},
		{
			name:         "404 maps to ErrNotFound",
			statusCode:   http.StatusNotFound,
			body:         `{"error":"crawl not found"}`,
			wantSentinel: cli.ErrNotFound,
			wantMessage:  "crawl not found",
		},
		{
			name:         "409 maps to ErrConflict",
			statusCode:   http.StatusConflict,
			body:         `{"error":"cannot delete an active crawl"}`,
			wantSentinel: cli.ErrConflict,
			wantMessage:  "cannot delete an active crawl",
		},
		{
			name:         "429 maps to ErrRateLimited",
			statusCode:   http.StatusTooManyRequests,
			body:         `{"error":"hourly crawl limit reached"}`,
			wantSentinel: cli.ErrRateLimited,
			wantMessage:  "hourly crawl limit reached",
		},
		{
			name:        "non-JSON 502 falls back to status text",
			statusCode:  http.StatusBadGateway,
			body:        `<html>502 Bad Gateway</html>`,
			wantMessage: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.statusCode)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer srv.Close()

			client, err := cli.NewClient(srv.URL, "secret", "")
			if err != nil {
				t.Fatalf("NewClient() error = %v", err)
			}

			err = client.DeleteCrawl(t.Context(), crawlID)
			if err == nil {
				t.Fatalf("DeleteCrawl() = nil, want error for status %d", tt.statusCode)
			}

			apiErr, ok := errors.AsType[*cli.APIError](err)
			if !ok {
				t.Fatalf("DeleteCrawl() error = %T, want *cli.APIError", err)
			}
			if apiErr.StatusCode != tt.statusCode {
				t.Errorf("StatusCode = %d, want %d", apiErr.StatusCode, tt.statusCode)
			}
			if apiErr.Message != tt.wantMessage {
				t.Errorf("Message = %q, want %q", apiErr.Message, tt.wantMessage)
			}
			if tt.wantSentinel != nil && !errors.Is(err, tt.wantSentinel) {
				t.Errorf("errors.Is(%v) = false, want true", tt.wantSentinel)
			}
		})
	}
}
