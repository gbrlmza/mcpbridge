// Package auth implements OAuth for remote MCP servers with tokens persisted
// to local files.
package auth

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"golang.org/x/oauth2"

	"github.com/gbrlmza/mcpbridge/internal/config"
)

// Record is everything needed to reuse and refresh a token without repeating
// the browser flow.
type Record struct {
	Server       string           `json:"server"`
	ServerURL    string           `json:"serverUrl"`
	ClientID     string           `json:"clientId"`
	ClientSecret string           `json:"clientSecret,omitempty"`
	AuthURL      string           `json:"authUrl"`
	TokenURL     string           `json:"tokenUrl"`
	AuthStyle    oauth2.AuthStyle `json:"authStyle"`
	RedirectURL  string           `json:"redirectUrl,omitempty"`
	Scopes       []string         `json:"scopes,omitempty"`
	Token        *oauth2.Token    `json:"token"`
	UpdatedAt    time.Time        `json:"updatedAt"`
}

// OAuthConfig rebuilds the oauth2 config used for refreshes.
func (r *Record) OAuthConfig() *oauth2.Config {
	return &oauth2.Config{
		ClientID:     r.ClientID,
		ClientSecret: r.ClientSecret,
		Endpoint: oauth2.Endpoint{
			AuthURL:   r.AuthURL,
			TokenURL:  r.TokenURL,
			AuthStyle: r.AuthStyle,
		},
		RedirectURL: r.RedirectURL,
		Scopes:      r.Scopes,
	}
}

// Store keeps one token file per server in Dir.
type Store struct {
	Dir string
}

// NewStore returns a store rooted at the default tokens directory.
func NewStore() *Store { return &Store{Dir: config.TokensDir()} }

var unsafeChars = regexp.MustCompile(`[^A-Za-z0-9._-]`)

// Path returns the token file path for a server.
func (s *Store) Path(server string) string {
	return filepath.Join(s.Dir, unsafeChars.ReplaceAllString(server, "_")+".json")
}

// Load returns the stored record, or nil if there is none.
func (s *Store) Load(server string) (*Record, error) {
	data, err := os.ReadFile(s.Path(server))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r Record
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// Save writes the record with owner-only permissions.
func (s *Store) Save(r *Record) error {
	r.UpdatedAt = time.Now().UTC()
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	return config.WriteFileAtomic(s.Path(r.Server), append(data, '\n'), 0o600)
}

// Delete removes the stored record. It reports whether one existed.
func (s *Store) Delete(server string) (bool, error) {
	err := os.Remove(s.Path(server))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}
