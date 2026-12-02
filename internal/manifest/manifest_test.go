package manifest

import (
	"path/filepath"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "manifest.json")
	m, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Servers) != 0 {
		t.Fatal("missing manifest should load empty")
	}
	m.Servers["grafana"] = &Server{
		Name: "grafana", URL: "https://g/mcp", Auth: AuthNone,
		Tools: []*mcp.Tool{{Name: "list_datasources", InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"limit": map[string]any{"type": "integer"}},
		}}},
	}
	if err := m.Save(path); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	tool := got.Servers["grafana"].Tool("list_datasources")
	if tool == nil {
		t.Fatal("tool missing after round trip")
	}
	props := tool.InputSchema.(map[string]any)["properties"].(map[string]any)
	if props["limit"].(map[string]any)["type"] != "integer" {
		t.Errorf("schema lost: %v", tool.InputSchema)
	}
	if got.Version != Version || got.GeneratedAt.IsZero() {
		t.Errorf("version=%d generatedAt=%v", got.Version, got.GeneratedAt)
	}
}
