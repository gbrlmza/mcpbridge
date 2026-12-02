package mcpclient

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/oauth2"

	"github.com/gbrlmza/mcpbridge/internal/auth"
)

type echoIn struct {
	Text string `json:"text"`
}

func newMCPHandler(jsonResponse bool) http.Handler {
	srv := mcp.NewServer(&mcp.Implementation{Name: "fake", Version: "1"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "echo", Description: "Echo text back"},
		func(ctx context.Context, req *mcp.CallToolRequest, in echoIn) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "echo: " + in.Text}}}, nil, nil
		})
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv },
		&mcp.StreamableHTTPOptions{JSONResponse: jsonResponse})
}

// requireBearer rejects requests without "Bearer <token>" like an OAuth
// protected MCP server.
func requireBearer(token string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func callEcho(t *testing.T, ctx context.Context, sess *Session) string {
	t.Helper()
	tools, err := sess.ListTools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 1 || tools[0].Name != "echo" {
		t.Fatalf("tools = %v", tools)
	}
	res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "echo", Arguments: map[string]any{"text": "hi"}})
	if err != nil {
		t.Fatal(err)
	}
	return res.Content[0].(*mcp.TextContent).Text
}

func TestConnectJSONAndSSE(t *testing.T) {
	for _, jsonResp := range []bool{true, false} {
		name := "sse"
		if jsonResp {
			name = "json"
		}
		t.Run(name, func(t *testing.T) {
			ts := httptest.NewServer(newMCPHandler(jsonResp))
			defer ts.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			sess, err := Connect(ctx, Target{Name: "fake", URL: ts.URL}, Options{Store: &auth.Store{Dir: t.TempDir()}})
			if err != nil {
				t.Fatal(err)
			}
			defer sess.Close()
			if got := callEcho(t, ctx, sess); got != "echo: hi" {
				t.Errorf("got %q", got)
			}
		})
	}
}

func TestLoginRequiredWithoutToken(t *testing.T) {
	ts := httptest.NewServer(requireBearer("good", newMCPHandler(true)))
	defer ts.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := Connect(ctx, Target{Name: "secure", URL: ts.URL}, Options{Store: &auth.Store{Dir: t.TempDir()}})
	var lr *auth.LoginRequiredError
	if !errors.As(err, &lr) || lr.Server != "secure" {
		t.Fatalf("err = %v, want LoginRequiredError", err)
	}
}

func TestStoredTokenIsReused(t *testing.T) {
	ts := httptest.NewServer(requireBearer("good", newMCPHandler(true)))
	defer ts.Close()
	store := &auth.Store{Dir: t.TempDir()}
	if err := store.Save(&auth.Record{
		Server: "secure", ServerURL: ts.URL, ClientID: "c", TokenURL: ts.URL + "/token",
		Token: &oauth2.Token{AccessToken: "good", TokenType: "Bearer", Expiry: time.Now().Add(time.Hour)},
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sess, err := Connect(ctx, Target{Name: "secure", URL: ts.URL}, Options{Store: store})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	if got := callEcho(t, ctx, sess); got != "echo: hi" {
		t.Errorf("got %q", got)
	}
}

func TestExpiredTokenIsRefreshedAndSaved(t *testing.T) {
	var refreshes atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if r.Form.Get("grant_type") != "refresh_token" || r.Form.Get("refresh_token") != "rt" {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		refreshes.Add(1)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"access_token": "good", "token_type": "Bearer", "expires_in": 3600})
	})
	mux.Handle("/mcp", requireBearer("good", newMCPHandler(true)))
	ts := httptest.NewServer(mux)
	defer ts.Close()

	store := &auth.Store{Dir: t.TempDir()}
	if err := store.Save(&auth.Record{
		Server: "secure", ServerURL: ts.URL + "/mcp", ClientID: "c", TokenURL: ts.URL + "/token",
		AuthStyle: oauth2.AuthStyleInParams,
		Token:     &oauth2.Token{AccessToken: "stale", RefreshToken: "rt", Expiry: time.Now().Add(-time.Hour)},
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sess, err := Connect(ctx, Target{Name: "secure", URL: ts.URL + "/mcp"}, Options{Store: store})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	if got := callEcho(t, ctx, sess); got != "echo: hi" {
		t.Errorf("got %q", got)
	}
	if refreshes.Load() != 1 {
		t.Errorf("refreshes = %d, want 1", refreshes.Load())
	}
	rec, err := store.Load("secure")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Token.AccessToken != "good" || rec.Token.RefreshToken != "rt" {
		t.Errorf("saved token = %+v", rec.Token)
	}
}

func TestRevokedRefreshTokenAsksForLogin(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error":"invalid_grant","error_description":"refresh token revoked"}`))
	})
	mux.Handle("/mcp", requireBearer("good", newMCPHandler(true)))
	ts := httptest.NewServer(mux)
	defer ts.Close()

	store := &auth.Store{Dir: t.TempDir()}
	store.Save(&auth.Record{
		Server: "secure", ServerURL: ts.URL + "/mcp", ClientID: "c", TokenURL: ts.URL + "/token",
		AuthStyle: oauth2.AuthStyleInParams,
		Token:     &oauth2.Token{AccessToken: "stale", RefreshToken: "rt", Expiry: time.Now().Add(-time.Hour)},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := Connect(ctx, Target{Name: "secure", URL: ts.URL + "/mcp"}, Options{Store: store})
	var lr *auth.LoginRequiredError
	if !errors.As(err, &lr) {
		t.Fatalf("err = %v, want LoginRequiredError", err)
	}
	if lr.Cause == nil || !strings.Contains(lr.Error(), "revoked") {
		t.Errorf("error should mention refresh failure: %v", lr)
	}
}

func TestHeadersAreExpanded(t *testing.T) {
	t.Setenv("MCPBRIDGE_TEST_KEY", "secret")
	var got atomic.Value
	inner := newMCPHandler(true)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Store(r.Header.Get("X-Api-Key"))
		inner.ServeHTTP(w, r)
	}))
	defer ts.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sess, err := Connect(ctx, Target{Name: "h", URL: ts.URL, Headers: map[string]string{"X-Api-Key": "${MCPBRIDGE_TEST_KEY}"}},
		Options{Store: &auth.Store{Dir: t.TempDir()}})
	if err != nil {
		t.Fatal(err)
	}
	sess.Close()
	if got.Load() != "secret" {
		t.Errorf("header = %v", got.Load())
	}
}
