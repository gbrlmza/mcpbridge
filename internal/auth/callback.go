package auth

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"runtime"
	"time"

	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
)

// LoginTimeout bounds how long we wait for the browser redirect.
const LoginTimeout = 5 * time.Minute

type callbackResult struct {
	res *sdkauth.AuthorizationResult
	err error
}

// callbackServer receives the OAuth redirect on a loopback port.
type callbackServer struct {
	ln     net.Listener
	srv    *http.Server
	result chan callbackResult
}

func newCallbackServer() (*callbackServer, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("start login callback listener: %w", err)
	}
	cb := &callbackServer{ln: ln, result: make(chan callbackResult, 1)}
	mux := http.NewServeMux()
	mux.HandleFunc("/callback", cb.handle)
	cb.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go cb.srv.Serve(ln)
	return cb, nil
}

func (cb *callbackServer) RedirectURL() string {
	return fmt.Sprintf("http://%s/callback", cb.ln.Addr().String())
}

func (cb *callbackServer) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	cb.srv.Shutdown(ctx)
}

func (cb *callbackServer) handle(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var res callbackResult
	if e := q.Get("error"); e != "" {
		res.err = fmt.Errorf("authorization denied: %s %s", e, q.Get("error_description"))
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(w, "<html><body><h3>mcpbridge login failed</h3><p>%s</p></body></html>", e)
	} else {
		res.res = &sdkauth.AuthorizationResult{Code: q.Get("code"), State: q.Get("state"), Iss: q.Get("iss")}
		fmt.Fprint(w, "<html><body><h3>mcpbridge login complete</h3><p>You can close this tab.</p></body></html>")
	}
	select {
	case cb.result <- res:
	default:
	}
}

// Fetcher opens the authorization URL and waits for the redirect.
func (cb *callbackServer) Fetcher(server string, prompt io.Writer) sdkauth.AuthorizationCodeFetcher {
	return func(ctx context.Context, args *sdkauth.AuthorizationArgs) (*sdkauth.AuthorizationResult, error) {
		if prompt != nil {
			fmt.Fprintf(prompt, "Opening browser to log in to %s. If it does not open, visit:\n\n  %s\n\n", server, args.URL)
		}
		if err := openBrowser(args.URL); err != nil && prompt != nil {
			fmt.Fprintf(prompt, "could not open browser: %v\n", err)
		}
		timer := time.NewTimer(LoginTimeout)
		defer timer.Stop()
		select {
		case r := <-cb.result:
			return r.res, r.err
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
			return nil, fmt.Errorf("timed out after %s waiting for browser login", LoginTimeout)
		}
	}
}

func openBrowser(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	return cmd.Start()
}
