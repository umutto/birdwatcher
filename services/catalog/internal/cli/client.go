// Package cli implements the Birdwatcher catalog terminal client, API client, and credential store.
package cli

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"uuid"
)

// Client HTTP defaults and response safety limits.
const (
	userAgentPrefix    = "birdwatcher-cli/"
	defaultHTTPTimeout = 15 * time.Second
	maxErrorBodyBytes  = 8 * 1024
)

// Client communicates with the Birdwatcher catalog HTTP API.
type Client struct {
	baseURL     string
	adminAPIKey string
	userAgent   string

	httpClient *http.Client
}

// createCrawlRequest is the JSON request body for starting a new crawl job.
type createCrawlRequest struct {
	TargetURL string `json:"target_url"`
}

// apiErrorResponse mirrors the catalog API's JSON error payload.
type apiErrorResponse struct {
	Error string `json:"error"`
}

// NewClient validates baseURL and returns an HTTP client for the catalog API.
func NewClient(baseURL, adminAPIKey, version string) (*Client, error) {
	normalized, err := NormalizeURL(baseURL)
	if err != nil {
		return nil, fmt.Errorf("normalize url: %w", err)
	}

	return &Client{
		baseURL:     normalized,
		adminAPIKey: strings.TrimSpace(adminAPIKey),
		userAgent:   userAgentPrefix + cmp.Or(strings.TrimSpace(version), "dev"),
		httpClient: &http.Client{
			Timeout: defaultHTTPTimeout,
		},
	}, nil
}

// HasAdminKey reports whether the client was configured with an admin API key.
func (c *Client) HasAdminKey() bool {
	return c.adminAPIKey != ""
}

// ListCrawls fetches a paginated slice of crawls with sighting summaries.
func (c *Client) ListCrawls(ctx context.Context, limit, offset int) ([]Crawl, error) {
	if limit <= 0 {
		return nil, errors.New("limit must be greater than 0")
	}
	if offset < 0 {
		return nil, errors.New("offset cannot be negative")
	}

	query := url.Values{}
	query.Set("limit", strconv.Itoa(limit))
	query.Set("offset", strconv.Itoa(offset))

	req, err := c.newRequest(ctx, http.MethodGet, "/api/v1/crawls?"+query.Encode(), nil)
	if err != nil {
		return nil, err
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("send request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, decodeAPIError(resp)
	}

	var crawls []Crawl
	if err := json.NewDecoder(resp.Body).Decode(&crawls); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}

	return crawls, nil
}

// CreateCrawl starts a new crawl job for targetURL and returns the created crawl.
func (c *Client) CreateCrawl(ctx context.Context, targetURL string) (Crawl, error) {
	normalized, err := normalizeTargetURL(targetURL)
	if err != nil {
		return Crawl{}, fmt.Errorf("normalize target url: %w", err)
	}

	payload, err := json.Marshal(createCrawlRequest{TargetURL: normalized})
	if err != nil {
		return Crawl{}, fmt.Errorf("marshal request: %w", err)
	}

	req, err := c.newRequest(ctx, http.MethodPost, "/api/v1/crawls", bytes.NewReader(payload))
	if err != nil {
		return Crawl{}, err
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return Crawl{}, fmt.Errorf("send request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusCreated {
		return Crawl{}, decodeAPIError(resp)
	}

	var crawl Crawl
	if err := json.NewDecoder(resp.Body).Decode(&crawl); err != nil {
		return Crawl{}, fmt.Errorf("decode response: %w", err)
	}

	return crawl, nil
}

// DeleteCrawl deletes a terminal crawl job by its full UUID.
func (c *Client) DeleteCrawl(ctx context.Context, id string) error {
	crawlID, err := uuid.Parse(strings.TrimSpace(id))
	if err != nil {
		return fmt.Errorf("parse crawl id: %w", err)
	}

	req, err := c.newRequest(ctx, http.MethodDelete, "/api/v1/crawls/"+crawlID.String(), nil)
	if err != nil {
		return err
	}
	if c.adminAPIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.adminAPIKey)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("send request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusNoContent {
		return decodeAPIError(resp)
	}

	return nil
}

// newRequest builds an HTTP request with standard Birdwatcher CLI headers attached.
func (c *Client) newRequest(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	return req, nil
}

// decodeAPIError reads a bounded error response body and returns a typed *APIError.
func decodeAPIError(resp *http.Response) error {
	var msg string
	if data, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes)); err == nil {
		var payload apiErrorResponse
		if err := json.Unmarshal(data, &payload); err == nil {
			msg = strings.TrimSpace(payload.Error)
		}
	}

	var sentinel error
	switch resp.StatusCode {
	case http.StatusBadRequest:
		sentinel = ErrBadRequest
	case http.StatusUnauthorized:
		sentinel = ErrUnauthorized
	case http.StatusNotFound:
		sentinel = ErrNotFound
	case http.StatusConflict:
		sentinel = ErrConflict
	case http.StatusTooManyRequests:
		sentinel = ErrRateLimited
	}

	return &APIError{
		StatusCode: resp.StatusCode,
		Message:    msg,
		Err:        sentinel,
	}
}
