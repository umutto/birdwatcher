package cli

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// Sentinel errors returned by the catalog API client and CLI.
var (
	ErrBadRequest        = errors.New("bad request")
	ErrUnauthorized      = errors.New("unauthorized")
	ErrNotFound          = errors.New("not found")
	ErrConflict          = errors.New("conflict")
	ErrRateLimited       = errors.New("rate limited")
	ErrMissingAdminToken = errors.New("admin token missing or invalid — run 'birdwatcher token set' or set ADMIN_API_KEY")
)

// APIError represents a non-2xx HTTP error response from the catalog API.
type APIError struct {
	StatusCode int
	Message    string
	Err        error
}

// Error returns a formatted description of the HTTP status code and server error message.
func (e *APIError) Error() string {
	msg := cmp.Or(
		strings.TrimSpace(e.Message),
		strings.ToLower(http.StatusText(e.StatusCode)),
		"unknown error",
	)
	return fmt.Sprintf("status %d: %s", e.StatusCode, msg)
}

// Unwrap returns the underlying sentinel error for errors.Is matching.
func (e *APIError) Unwrap() error {
	return e.Err
}
