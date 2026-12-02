package config

import (
	"testing"
)

func TestParseServers(t *testing.T) {
	data := []byte(`{
  // comments and trailing commas are allowed
  "context7": {"url": "https://mcp.context7.com/mcp"},
  "off": {"enabled": false, "url": "https://example.com/mcp"},
  "keyed": {"url": "https://a/mcp", "headers": {"X-Key": "${KEY}"}},
}`)
	servers, err := ParseServers(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(servers) != 3 {
		t.Fatalf("got %d servers", len(servers))
	}
	if s := servers["context7"]; s.Name != "context7" || s.URL != "https://mcp.context7.com/mcp" || !s.IsEnabled() {
		t.Errorf("context7 = %+v", s)
	}
	if servers["off"].IsEnabled() {
		t.Error("off should be disabled")
	}
	if servers["keyed"].Headers["X-Key"] != "${KEY}" {
		t.Errorf("headers = %v", servers["keyed"].Headers)
	}
}

func TestParseServersRejectsNonObject(t *testing.T) {
	if _, err := ParseServers([]byte(`[]`)); err == nil {
		t.Error("want error for non-object")
	}
}
