package config

import (
	"os"
	"path/filepath"
)

// Home returns the mcpbridge state directory: $MCPBRIDGE_HOME, or
// ~/.config/mcpbridge.
func Home() string {
	if h := os.Getenv("MCPBRIDGE_HOME"); h != "" {
		return h
	}
	if h, err := os.UserHomeDir(); err == nil {
		return filepath.Join(h, ".config", "mcpbridge")
	}
	return ".mcpbridge"
}

// ServersPath resolves the servers file: flag, then $MCPBRIDGE_SERVERS, then
// <home>/servers.json.
func ServersPath(flag string) string {
	return resolve(flag, "MCPBRIDGE_SERVERS", "servers.json")
}

// ManifestPath resolves the manifest file: flag, then $MCPBRIDGE_MANIFEST,
// then <home>/manifest.json.
func ManifestPath(flag string) string {
	return resolve(flag, "MCPBRIDGE_MANIFEST", "manifest.json")
}

// TokensDir is where OAuth tokens are stored.
func TokensDir() string { return filepath.Join(Home(), "tokens") }

func resolve(flag, env, name string) string {
	if flag != "" {
		return flag
	}
	if v := os.Getenv(env); v != "" {
		return v
	}
	return filepath.Join(Home(), name)
}
