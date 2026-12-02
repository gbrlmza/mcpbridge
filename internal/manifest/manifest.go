// Package manifest stores the tools discovered from each MCP server, so the
// CLI can build commands without contacting the servers.
package manifest

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gbrlmza/mcpbridge/internal/config"
)

// Version is the current manifest format version.
const Version = 1

// Manifest is the on-disk manifest.
type Manifest struct {
	Version     int                `json:"version"`
	GeneratedAt time.Time          `json:"generatedAt"`
	Servers     map[string]*Server `json:"servers"`
}

// Server is the synced state of one MCP server.
type Server struct {
	Name string `json:"name"`
	URL  string `json:"url,omitempty"`
	// Headers, args and env are stored unexpanded, so ${VAR} references are
	// resolved at run time.
	Headers         map[string]string   `json:"headers,omitempty"`
	Command         string              `json:"command,omitempty"`
	Args            []string            `json:"args,omitempty"`
	Env             map[string]string   `json:"env,omitempty"`
	Auth            string              `json:"auth"`
	ServerInfo      *mcp.Implementation `json:"serverInfo,omitempty"`
	ProtocolVersion string              `json:"protocolVersion,omitempty"`
	Instructions    string              `json:"instructions,omitempty"`
	SyncedAt        time.Time           `json:"syncedAt"`
	LastError       string              `json:"lastError,omitempty"`
	Tools           []*mcp.Tool         `json:"tools"`
}

// Auth values.
const (
	AuthNone  = "none"
	AuthOAuth = "oauth"
)

// Tool returns the named tool, or nil.
func (s *Server) Tool(name string) *mcp.Tool {
	for _, t := range s.Tools {
		if t.Name == name {
			return t
		}
	}
	return nil
}

// Endpoint describes where the server lives, for display.
func (s *Server) Endpoint() string {
	if s.Command != "" {
		return strings.TrimSpace(s.Command + " " + strings.Join(s.Args, " "))
	}
	return s.URL
}

// New returns an empty manifest.
func New() *Manifest {
	return &Manifest{Version: Version, Servers: map[string]*Server{}}
}

// Load reads a manifest. A missing file yields an empty manifest.
func Load(path string) (*Manifest, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return New(), nil
	}
	if err != nil {
		return nil, err
	}
	m := New()
	if err := json.Unmarshal(data, m); err != nil {
		return nil, fmt.Errorf("parse manifest %s: %w", path, err)
	}
	if m.Version > Version {
		return nil, fmt.Errorf("manifest %s has version %d; this binary supports up to %d", path, m.Version, Version)
	}
	if m.Servers == nil {
		m.Servers = map[string]*Server{}
	}
	return m, nil
}

// Save writes the manifest atomically.
func (m *Manifest) Save(path string) error {
	m.Version = Version
	m.GeneratedAt = time.Now().UTC()
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return config.WriteFileAtomic(path, append(data, '\n'), 0o644)
}
