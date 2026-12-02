// Package mcpclient connects to remote MCP servers over Streamable HTTP.
package mcpclient

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gbrlmza/mcpbridge/internal/auth"
)

// Version is reported to servers as the client version.
var Version = "dev"

// Target identifies a server to connect to.
type Target struct {
	Name    string
	URL     string
	Headers map[string]string
}

// Options control authentication behaviour.
type Options struct {
	Store *auth.Store
	// Interactive allows opening a browser to log in when the server rejects
	// or lacks a token.
	Interactive bool
	// Prompt receives login instructions.
	Prompt io.Writer
}

// Session is a connected MCP session plus its auth handler.
type Session struct {
	*mcp.ClientSession
	Auth *auth.Handler
}

// Connect opens a session and performs the MCP initialize handshake.
func Connect(ctx context.Context, t Target, opts Options) (*Session, error) {
	h, err := auth.NewHandler(t.Name, t.URL, opts.Store, opts.Interactive, opts.Prompt)
	if err != nil {
		return nil, err
	}
	httpClient := &http.Client{Transport: &headerTransport{headers: t.Headers, base: http.DefaultTransport}}
	transport := &mcp.StreamableClientTransport{
		Endpoint:             t.URL,
		HTTPClient:           httpClient,
		OAuthHandler:         h,
		DisableStandaloneSSE: true,
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "mcpbridge", Version: Version}, nil)
	cs, err := client.Connect(ctx, transport, nil)
	if err != nil {
		if lr := h.LoginRequired(); lr != nil {
			return nil, lr
		}
		return nil, fmt.Errorf("connect to %s (%s): %w", t.Name, t.URL, err)
	}
	return &Session{ClientSession: cs, Auth: h}, nil
}

// ListTools returns all tools, following pagination.
func (s *Session) ListTools(ctx context.Context) ([]*mcp.Tool, error) {
	var tools []*mcp.Tool
	for tool, err := range s.Tools(ctx, nil) {
		if err != nil {
			return nil, err
		}
		tools = append(tools, tool)
	}
	return tools, nil
}

type headerTransport struct {
	headers map[string]string
	base    http.RoundTripper
}

func (t *headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if len(t.headers) > 0 {
		req = req.Clone(req.Context())
		for k, v := range t.headers {
			req.Header.Set(k, os.ExpandEnv(v))
		}
	}
	return t.base.RoundTrip(req)
}
