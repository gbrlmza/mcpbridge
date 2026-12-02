package auth

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"

	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/oauth2"
)

// LoginRequiredError is returned when a server needs (re)authentication and
// interactive login is not allowed.
type LoginRequiredError struct {
	Server string
	// Cause is the token refresh failure, if any.
	Cause error
}

func (e *LoginRequiredError) Error() string {
	msg := fmt.Sprintf("server %q requires authentication: run `mcpbridge login %s` or rerun with --login", e.Server, e.Server)
	if e.Cause != nil {
		msg += fmt.Sprintf(" (stored token could not be refreshed: %v)", e.Cause)
	}
	return msg
}

func (e *LoginRequiredError) Unwrap() error { return e.Cause }

// Handler implements the SDK's OAuthHandler. It serves tokens from the local
// store, refreshes and re-saves them as needed, and only runs the browser flow
// when Interactive is set.
type Handler struct {
	Server      string
	ServerURL   string
	Store       *Store
	Interactive bool
	// Prompt receives login instructions (typically stderr).
	Prompt io.Writer
	// HTTPClient is used for discovery, registration and token requests.
	HTTPClient *http.Client

	mu            sync.Mutex
	record        *Record
	ts            oauth2.TokenSource
	refreshErr    error
	loggedIn      bool
	loginRequired *LoginRequiredError
}

var _ sdkauth.OAuthHandler = (*Handler)(nil)

// NewHandler loads any stored token for the server.
func NewHandler(server, serverURL string, store *Store, interactive bool, prompt io.Writer) (*Handler, error) {
	h := &Handler{
		Server:      server,
		ServerURL:   serverURL,
		Store:       store,
		Interactive: interactive,
		Prompt:      prompt,
		HTTPClient:  http.DefaultClient,
	}
	rec, err := store.Load(server)
	if err != nil {
		return nil, fmt.Errorf("load token for %s: %w", server, err)
	}
	if rec != nil && rec.ServerURL == serverURL && rec.Token != nil {
		h.useRecord(rec)
	}
	return h, nil
}

// LoggedIn reports whether this handler completed a browser login.
func (h *Handler) LoggedIn() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.loggedIn
}

// LoginRequired returns the error from the last non-interactive Authorize
// call, or nil.
func (h *Handler) LoginRequired() *LoginRequiredError {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.loginRequired
}

// AsLoginRequired returns err as a *LoginRequiredError if it is one or if the
// handler recorded one, and err otherwise.
func (h *Handler) AsLoginRequired(err error) error {
	if err == nil {
		return nil
	}
	var lr *LoginRequiredError
	if errors.As(err, &lr) {
		return lr
	}
	if lr := h.LoginRequired(); lr != nil {
		return lr
	}
	return err
}

// useRecord installs a token source for rec. Callers must not hold h.mu.
func (h *Handler) useRecord(rec *Record) {
	ctx := context.WithValue(context.Background(), oauth2.HTTPClient, h.HTTPClient)
	var base oauth2.TokenSource
	if rec.Token.RefreshToken == "" {
		if !rec.Token.Valid() {
			// Expired with no way to refresh: send no token so the server
			// replies 401 and Authorize runs.
			return
		}
		base = oauth2.StaticTokenSource(rec.Token)
	} else {
		base = rec.OAuthConfig().TokenSource(ctx, rec.Token)
	}
	h.record = rec
	h.ts = &persistingSource{h: h, base: base, last: rec.Token.AccessToken}
}

// TokenSource implements sdkauth.OAuthHandler.
func (h *Handler) TokenSource(context.Context) (oauth2.TokenSource, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ts == nil {
		return nil, nil
	}
	return h.ts, nil
}

// Authorize implements sdkauth.OAuthHandler. It is called by the transport
// after a 401 or 403 response.
func (h *Handler) Authorize(ctx context.Context, req *http.Request, resp *http.Response) error {
	if resp.StatusCode == http.StatusForbidden && !insufficientScope(resp) {
		// Not an auth problem we can fix; let the transport surface the 403.
		resp.Body.Close()
		return nil
	}
	h.mu.Lock()
	interactive, alreadyLoggedIn, refreshErr := h.Interactive, h.loggedIn, h.refreshErr
	h.mu.Unlock()

	if !interactive {
		resp.Body.Close()
		lr := &LoginRequiredError{Server: h.Server, Cause: refreshErr}
		h.mu.Lock()
		h.loginRequired = lr
		h.mu.Unlock()
		return lr
	}
	if alreadyLoggedIn {
		resp.Body.Close()
		return fmt.Errorf("server %q rejected the token obtained from a fresh login", h.Server)
	}
	return h.login(ctx, req, resp)
}

func insufficientScope(resp *http.Response) bool {
	cs, err := oauthex.ParseWWWAuthenticate(resp.Header.Values("WWW-Authenticate"))
	if err != nil {
		return false
	}
	for _, c := range cs {
		if c.Params["error"] == "insufficient_scope" {
			return true
		}
	}
	return false
}

func (h *Handler) login(ctx context.Context, req *http.Request, resp *http.Response) error {
	cb, err := newCallbackServer()
	if err != nil {
		resp.Body.Close()
		return err
	}
	defer cb.Close()

	inner, err := sdkauth.NewAuthorizationCodeHandler(&sdkauth.AuthorizationCodeHandlerConfig{
		DynamicClientRegistrationConfig: &sdkauth.DynamicClientRegistrationConfig{
			Metadata: &oauthex.ClientRegistrationMetadata{
				ClientName:              "mcpbridge",
				RedirectURIs:            []string{cb.RedirectURL()},
				GrantTypes:              []string{"authorization_code", "refresh_token"},
				ResponseTypes:           []string{"code"},
				TokenEndpointAuthMethod: "none",
			},
		},
		RedirectURL:              cb.RedirectURL(),
		AuthorizationCodeFetcher: cb.Fetcher(h.Server, h.Prompt),
		RequestRefreshToken:      true,
		AcceptUnadvertisedIss:    true,
		Client:                   h.HTTPClient,
		NewTokenSource: func(ctx context.Context, cfg *oauth2.Config, tok *oauth2.Token) (oauth2.TokenSource, error) {
			rec := &Record{
				Server:       h.Server,
				ServerURL:    h.ServerURL,
				ClientID:     cfg.ClientID,
				ClientSecret: cfg.ClientSecret,
				AuthURL:      cfg.Endpoint.AuthURL,
				TokenURL:     cfg.Endpoint.TokenURL,
				AuthStyle:    cfg.Endpoint.AuthStyle,
				RedirectURL:  cfg.RedirectURL,
				Scopes:       cfg.Scopes,
				Token:        tok,
			}
			if err := h.Store.Save(rec); err != nil {
				return nil, fmt.Errorf("save token: %w", err)
			}
			h.mu.Lock()
			h.refreshErr = nil
			h.loggedIn = true
			h.mu.Unlock()
			h.useRecord(rec)
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.ts == nil {
				return oauth2.StaticTokenSource(tok), nil
			}
			return h.ts, nil
		},
	})
	if err != nil {
		resp.Body.Close()
		return err
	}
	if err := inner.Authorize(ctx, req, resp); err != nil {
		return fmt.Errorf("login to %s failed: %w", h.Server, err)
	}
	if h.Prompt != nil {
		fmt.Fprintf(h.Prompt, "Logged in to %s; token saved to %s\n", h.Server, h.Store.Path(h.Server))
	}
	return nil
}

// persistingSource wraps a refreshing token source and saves new tokens.
type persistingSource struct {
	h    *Handler
	base oauth2.TokenSource
	mu   sync.Mutex
	last string
}

func (p *persistingSource) Token() (*oauth2.Token, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	tok, err := p.base.Token()
	if err != nil {
		p.h.mu.Lock()
		p.h.refreshErr = err
		p.h.mu.Unlock()
		// The transport treats invalid_grant as "send the request without a
		// token", so the server's 401 reaches Authorize (login or a clear
		// LoginRequiredError) instead of failing on the refresh error.
		var re *oauth2.RetrieveError
		if errors.As(err, &re) && re.ErrorCode == "invalid_grant" {
			return nil, err
		}
		return nil, &oauth2.RetrieveError{ErrorCode: "invalid_grant", ErrorDescription: err.Error()}
	}
	if tok.AccessToken != p.last {
		p.last = tok.AccessToken
		p.h.mu.Lock()
		rec := p.h.record
		p.h.mu.Unlock()
		if rec != nil {
			updated := *rec
			updated.Token = tok
			if err := p.h.Store.Save(&updated); err != nil && p.h.Prompt != nil {
				fmt.Fprintf(p.h.Prompt, "warning: could not save refreshed token for %s: %v\n", p.h.Server, err)
			}
			p.h.mu.Lock()
			p.h.record = &updated
			p.h.mu.Unlock()
		}
	}
	return tok, nil
}
