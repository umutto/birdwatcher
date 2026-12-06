package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
)

const (
	defaultLimit = 20
	maxLimit     = 100
)

// parsePagination extracts limit and offset query parameters from r, applying safe defaults and bounds.
func parsePagination(r *http.Request) (limit, offset int32) {
	q := r.URL.Query()

	limit = defaultLimit
	if l, err := strconv.ParseInt(q.Get("limit"), 10, 32); err == nil && l > 0 {
		limit = min(int32(l), maxLimit)
	}

	if o, err := strconv.ParseInt(q.Get("offset"), 10, 32); err == nil && o >= 0 {
		offset = int32(o)
	}

	return limit, offset
}

// decodeJSON decodes a JSON request body into dst, writing a 400 or 413 error response on failure.
func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return false
		}
		writeError(w, http.StatusBadRequest, "invalid request body")
		return false
	}
	return true
}
