package cli

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// NormalizeURL trims, validates, and canonicalizes an HTTP(S) base URL for credential keying and API requests.
func NormalizeURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("url cannot be empty")
	}

	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("parse url: %w", err)
	}

	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)

	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", errors.New("url must use http or https with a non-empty host")
	}
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", errors.New("url must not include userinfo, query, or fragment")
	}

	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""

	return u.String(), nil
}

// CrawlWebURL returns the web dashboard URL for a crawl job, or an empty string if either input is blank.
func CrawlWebURL(baseURL, id string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	id = strings.TrimSpace(id)
	if base == "" || id == "" {
		return ""
	}

	return base + "/crawls/" + url.PathEscape(id)
}

// normalizeTargetURL trims, defaults scheme-less inputs to https, and validates a crawl target URL.
func normalizeTargetURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("url cannot be empty")
	}
	if !strings.Contains(trimmed, "://") {
		trimmed = "https://" + trimmed
	}

	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("parse url: %w", err)
	}

	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)

	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("unsupported url scheme %q: must be http or https", u.Scheme)
	}
	if u.Hostname() == "" {
		return "", errors.New("url host cannot be empty")
	}
	if u.User != nil {
		return "", errors.New("url must not include userinfo")
	}

	return u.String(), nil
}
