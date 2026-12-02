// Package config loads the list of MCP servers and resolves mcpbridge paths.
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/tailscale/hujson"
)

// Server is one entry of the servers file.
type Server struct {
	Name    string            `json:"-"`
	URL     string            `json:"url"`
	Enabled *bool             `json:"enabled,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}

// IsEnabled reports whether the server should be used. Servers are enabled
// unless "enabled" is explicitly false.
func (s Server) IsEnabled() bool { return s.Enabled == nil || *s.Enabled }

// LoadServers reads a servers file: a JSON object mapping server names to
// servers. Comments and trailing commas are allowed.
func LoadServers(path string) (map[string]Server, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseServers(data)
}

// ParseServers parses servers file contents. See LoadServers.
func ParseServers(data []byte) (map[string]Server, error) {
	std, err := hujson.Standardize(data)
	if err != nil {
		return nil, fmt.Errorf("parse servers: %w", err)
	}
	servers := map[string]Server{}
	if err := json.Unmarshal(std, &servers); err != nil {
		return nil, fmt.Errorf("parse servers: %w", err)
	}
	for name, s := range servers {
		s.Name = name
		servers[name] = s
	}
	return servers, nil
}

// SortedNames returns the map keys in alphabetical order.
func SortedNames[T any](m map[string]T) []string {
	names := make([]string, 0, len(m))
	for n := range m {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// WriteFileAtomic writes data to a temp file in the same directory and renames
// it over path, creating parent directories as needed.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
