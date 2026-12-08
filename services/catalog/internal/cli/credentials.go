package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// CredentialStore reads and writes per-server admin tokens in a JSON file.
type CredentialStore struct {
	path string
}

// NewCredentialStore creates a CredentialStore backed by the given file path.
func NewCredentialStore(path string) *CredentialStore {
	return &CredentialStore{
		path: path,
	}
}

// DefaultCredentialsPath returns the OS-appropriate path to the CLI credentials file.
func DefaultCredentialsPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("user config dir: %w", err)
	}

	return filepath.Join(dir, "birdwatcher", "credentials.json"), nil
}

// Set stores a trimmed admin token for the server URL using an atomic 0600 file write.
func (s *CredentialStore) Set(serverURL, token string) error {
	normalized, err := NormalizeURL(serverURL)
	if err != nil {
		return fmt.Errorf("normalize url: %w", err)
	}

	token = strings.TrimSpace(token)
	if token == "" {
		return errors.New("token cannot be empty")
	}

	creds, err := s.load()
	if err != nil {
		return err
	}

	creds[normalized] = token

	return s.save(creds)
}

// Resolve returns the admin token for the server URL, preferring the provided environment token over stored credentials.
func (s *CredentialStore) Resolve(serverURL, envToken string) (string, error) {
	normalized, err := NormalizeURL(serverURL)
	if err != nil {
		return "", fmt.Errorf("normalize url: %w", err)
	}

	if trimmed := strings.TrimSpace(envToken); trimmed != "" {
		return trimmed, nil
	}

	creds, err := s.load()
	if err != nil {
		return "", err
	}

	return strings.TrimSpace(creds[normalized]), nil
}

// Clear removes the stored token for the server URL and reports whether an entry existed.
func (s *CredentialStore) Clear(serverURL string) (bool, error) {
	normalized, err := NormalizeURL(serverURL)
	if err != nil {
		return false, fmt.Errorf("normalize url: %w", err)
	}

	creds, err := s.load()
	if err != nil {
		return false, err
	}

	if _, ok := creds[normalized]; !ok {
		return false, nil
	}

	delete(creds, normalized)
	if err := s.save(creds); err != nil {
		return false, err
	}

	return true, nil
}

// save writes creds to the store's file path atomically with 0600 permissions.
func (s *CredentialStore) save(creds map[string]string) error {
	data, err := json.MarshalIndent(creds, "", "  ")
	if err != nil {
		return fmt.Errorf("encode credentials: %w", err)
	}
	data = append(data, '\n')

	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create credentials dir: %w", err)
	}

	tmp, err := os.CreateTemp(dir, "credentials-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp credentials file: %w", err)
	}
	tmpName := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp credentials file: %w", err)
	}

	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp credentials file: %w", err)
	}

	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp credentials file: %w", err)
	}

	if err := os.Rename(tmpName, s.path); err != nil {
		return fmt.Errorf("replace credentials file: %w", err)
	}

	committed = true

	return nil
}

// load reads and decodes the stored credentials map, returning an empty map if the file does not exist.
func (s *CredentialStore) load() (map[string]string, error) {
	data, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return make(map[string]string), nil
		}
		return nil, fmt.Errorf("read credentials: %w", err)
	}

	var creds map[string]string
	if err := json.Unmarshal(data, &creds); err != nil {
		return nil, fmt.Errorf("decode credentials: %w", err)
	}

	if creds == nil {
		creds = make(map[string]string)
	}

	return creds, nil
}
