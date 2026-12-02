package mcpclient

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// When re-executed with this variable set, the test binary acts as a stdio
// MCP server.
const stdioServerEnv = "MCPBRIDGE_TEST_STDIO_SERVER"

func TestMain(m *testing.M) {
	switch os.Getenv(stdioServerEnv) {
	case "":
		os.Exit(m.Run())
	case "fail":
		fmt.Fprintln(os.Stderr, "boom: missing credentials")
		os.Exit(3)
	default:
		srv := mcp.NewServer(&mcp.Implementation{Name: "fake-stdio", Version: "1"}, nil)
		mcp.AddTool(srv, &mcp.Tool{Name: "echo", Description: "Echo text back"},
			func(ctx context.Context, req *mcp.CallToolRequest, in echoIn) (*mcp.CallToolResult, any, error) {
				text := "echo: " + in.Text + " " + os.Getenv("GREETING")
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: strings.TrimSpace(text)}}}, nil, nil
			})
		if err := srv.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
}

func TestConnectStdio(t *testing.T) {
	t.Setenv("MCPBRIDGE_TEST_NAME", "world")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sess, err := Connect(ctx, Target{
		Name:    "local",
		Command: os.Args[0],
		Args:    []string{"-test.run=^$"},
		Env:     map[string]string{stdioServerEnv: "1", "GREETING": "hello ${MCPBRIDGE_TEST_NAME}"},
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if sess.Auth != nil {
		t.Error("stdio sessions should not have an auth handler")
	}
	tools, err := sess.ListTools(ctx)
	if err != nil || len(tools) != 1 {
		t.Fatalf("tools=%v err=%v", tools, err)
	}
	res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "echo", Arguments: map[string]any{"text": "hi"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Content[0].(*mcp.TextContent).Text; got != "echo: hi hello world" {
		t.Errorf("got %q", got)
	}
	if err := sess.Close(); err != nil {
		t.Errorf("close: %v", err)
	}
}

func TestConnectStdioFailureIncludesStderr(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := Connect(ctx, Target{
		Name:    "broken",
		Command: os.Args[0],
		Env:     map[string]string{stdioServerEnv: "fail"},
	}, Options{})
	if err == nil {
		t.Fatal("want error")
	}
	if !strings.Contains(err.Error(), "boom: missing credentials") {
		t.Errorf("error should include server stderr: %v", err)
	}
}
