package cli_test

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/umutto/birdwatcher/services/catalog/internal/cli"
)

func TestNormalizeURL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		raw     string
		want    string
		wantErr bool
	}{
		{name: "canonicalizes case and trailing slashes", raw: "  HTTPS://Catalog.Example.COM:8080/api///  ", want: "https://catalog.example.com:8080/api"},
		{name: "trims root slash", raw: "http://localhost:8080/", want: "http://localhost:8080"},
		{name: "empty input", raw: "   ", wantErr: true},
		{name: "unsupported scheme", raw: "ftp://example.com", wantErr: true},
		{name: "missing hostname", raw: "http://:8080", wantErr: true},
		{name: "rejects query string", raw: "https://example.com?a=1", wantErr: true},
		{name: "rejects fragment", raw: "https://example.com#top", wantErr: true},
		{name: "rejects userinfo", raw: "https://user:pass@example.com", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := cli.NormalizeURL(tt.raw)
			if (err != nil) != tt.wantErr {
				t.Fatalf("NormalizeURL(%q) error = %v, wantErr %v", tt.raw, err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("NormalizeURL(%q) = %q, want %q", tt.raw, got, tt.want)
			}
		})
	}
}

func TestNormalizeTargetURL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		raw     string
		want    string
		wantErr bool
	}{
		{name: "prepends https when scheme omitted", raw: "www.allaboutbirds.org/guide", want: "https://www.allaboutbirds.org/guide"},
		{name: "preserves port path and query", raw: "Example.COM:8080/birds?page=2", want: "https://example.com:8080/birds?page=2"},
		{name: "keeps explicit http scheme", raw: "HTTP://Example.com/list", want: "http://example.com/list"},
		{name: "empty input", raw: " ", wantErr: true},
		{name: "unsupported scheme", raw: "ftp://example.com/birds", wantErr: true},
		{name: "missing hostname", raw: "https://:443", wantErr: true},
		{name: "rejects userinfo", raw: "https://user@example.com", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := cli.NormalizeTargetURL(tt.raw)
			if (err != nil) != tt.wantErr {
				t.Fatalf("NormalizeTargetURL(%q) error = %v, wantErr %v", tt.raw, err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("NormalizeTargetURL(%q) = %q, want %q", tt.raw, got, tt.want)
			}
		})
	}
}

func TestCredentialStore(t *testing.T) {
	t.Parallel()

	t.Run("isolates tokens per server URL and prefers env token", func(t *testing.T) {
		t.Parallel()

		path := filepath.Join(t.TempDir(), "birdwatcher", "credentials.json")
		store := cli.NewCredentialStore(path)

		if err := store.Set("HTTP://LOCALHOST:8080/", "  local-secret\n"); err != nil {
			t.Fatalf("Set(local) error = %v", err)
		}
		if err := store.Set("https://prod.example.com", "prod-secret"); err != nil {
			t.Fatalf("Set(prod) error = %v", err)
		}

		if runtime.GOOS != "windows" {
			info, err := os.Stat(path)
			if err != nil {
				t.Fatalf("Stat(%q) error = %v", path, err)
			}
			if perm := info.Mode().Perm(); perm != 0o600 {
				t.Errorf("credentials file perm = %o, want 600", perm)
			}
		}

		got, err := store.Resolve("http://localhost:8080", "")
		if err != nil {
			t.Fatalf("Resolve(local) error = %v", err)
		}
		if got != "local-secret" {
			t.Errorf("Resolve(local) = %q, want %q", got, "local-secret")
		}

		got, err = store.Resolve("https://prod.example.com/", "")
		if err != nil {
			t.Fatalf("Resolve(prod) error = %v", err)
		}
		if got != "prod-secret" {
			t.Errorf("Resolve(prod) = %q, want %q", got, "prod-secret")
		}

		got, err = store.Resolve("http://localhost:8080", " env-override ")
		if err != nil {
			t.Fatalf("Resolve(env override) error = %v", err)
		}
		if got != "env-override" {
			t.Errorf("Resolve(env override) = %q, want %q", got, "env-override")
		}

		removed, err := store.Clear("http://localhost:8080/")
		if err != nil {
			t.Fatalf("Clear(local) error = %v", err)
		}
		if !removed {
			t.Errorf("Clear(local) = false, want true")
		}

		removed, err = store.Clear("http://localhost:8080")
		if err != nil {
			t.Fatalf("Clear(local again) error = %v", err)
		}
		if removed {
			t.Errorf("Clear(local again) = true, want false")
		}

		got, err = store.Resolve("https://prod.example.com", "")
		if err != nil {
			t.Fatalf("Resolve(prod after clear) error = %v", err)
		}
		if got != "prod-secret" {
			t.Errorf("Resolve(prod after clear) = %q, want %q", got, "prod-secret")
		}
	})

	t.Run("handles missing file, null JSON, corrupt JSON, and empty token", func(t *testing.T) {
		t.Parallel()

		path := filepath.Join(t.TempDir(), "credentials.json")
		store := cli.NewCredentialStore(path)

		got, err := store.Resolve("http://localhost:8080", "")
		if err != nil {
			t.Fatalf("Resolve(missing file) error = %v", err)
		}
		if got != "" {
			t.Errorf("Resolve(missing file) = %q, want empty", got)
		}

		if err := store.Set("http://localhost:8080", "   "); err == nil {
			t.Errorf("Set(empty token) = nil, want error")
		}

		if err := os.WriteFile(path, []byte("null\n"), 0o600); err != nil {
			t.Fatalf("WriteFile(null) error = %v", err)
		}
		got, err = store.Resolve("http://localhost:8080", "")
		if err != nil {
			t.Fatalf("Resolve(null json) error = %v", err)
		}
		if got != "" {
			t.Errorf("Resolve(null json) = %q, want empty", got)
		}

		if err := os.WriteFile(path, []byte("{bad json"), 0o600); err != nil {
			t.Fatalf("WriteFile(corrupt) error = %v", err)
		}
		if _, err := store.Resolve("http://localhost:8080", ""); err == nil {
			t.Errorf("Resolve(corrupt json) = nil, want error")
		}
	})
}
