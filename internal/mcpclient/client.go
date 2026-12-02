// Package mcpclient connects to MCP servers over Streamable HTTP or stdio.
package mcpclient

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gbrlmza/mcpbridge/internal/auth"
)

// Version is reported to servers as the client version.
var Version = "dev"

// Target identifies a server to connect to: a URL, or a command to launch.
type Target struct {
	Name    string
	URL     string
	Headers map[string]string
	Command string
	Args    []string
	Env     map[string]string
}

// IsStdio reports whether the target is a local process.
func (t Target) IsStdio() bool { return t.Command != "" }

// Options control authentication behaviour.
type Options struct {
	Store *auth.Store
	// Interactive allows opening a browser to log in when the server rejects
	// or lacks a token.
	Interactive bool
	// Prompt receives login instructions.
	Prompt io.Writer
}

// Session is a connected MCP session. Auth is nil for stdio servers.
type Session struct {
	*mcp.ClientSession
	Auth *auth.Handler
}

// Connect opens a session and performs the MCP initialize handshake. For
// stdio targets this starts the process; Close stops it.
func Connect(ctx context.Context, t Target, opts Options) (*Session, error) {
	if t.IsStdio() {
		return connectStdio(ctx, t)
	}
	return connectHTTP(ctx, t, opts)
}

func newClient() *mcp.Client {
	return mcp.NewClient(&mcp.Implementation{Name: "mcpbridge", Version: Version}, nil)
}

func connectHTTP(ctx context.Context, t Target, opts Options) (*Session, error) {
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
	cs, err := newClient().Connect(ctx, transport, nil)
	if err != nil {
		if lr := h.LoginRequired(); lr != nil {
			return nil, lr
		}
		return nil, fmt.Errorf("connect to %s (%s): %w", t.Name, t.URL, err)
	}
	return &Session{ClientSession: cs, Auth: h}, nil
}

func connectStdio(ctx context.Context, t Target) (*Session, error) {
	args := make([]string, len(t.Args))
	for i, a := range t.Args {
		args[i] = os.ExpandEnv(a)
	}
	cmd := exec.Command(os.ExpandEnv(t.Command), args...)
	cmd.Env = os.Environ()
	for k, v := range t.Env {
		cmd.Env = append(cmd.Env, k+"="+os.ExpandEnv(v))
	}
	stderr := &tailBuffer{max: 4096}
	cmd.Stderr = stderr
	transport := &mcp.CommandTransport{Command: cmd, TerminateDuration: 2 * time.Second}
	cs, err := newClient().Connect(ctx, transport, nil)
	if err != nil {
		msg := fmt.Sprintf("start %s (%s): %v", t.Name, cmd.String(), err)
		if tail := strings.TrimSpace(stderr.String()); tail != "" {
			msg += "\nserver stderr:\n" + tail
		}
		return nil, fmt.Errorf("%s", msg)
	}
	return &Session{ClientSession: cs}, nil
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

// tailBuffer keeps the last max bytes written to it.
type tailBuffer struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if over := len(b.buf) - b.max; over > 0 {
		b.buf = b.buf[over:]
	}
	return len(p), nil
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}
