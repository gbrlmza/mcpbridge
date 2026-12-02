// Package cli implements the mcpbridge command line.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/gbrlmza/mcpbridge/internal/auth"
	"github.com/gbrlmza/mcpbridge/internal/config"
	"github.com/gbrlmza/mcpbridge/internal/manifest"
	"github.com/gbrlmza/mcpbridge/internal/mcpclient"
)

// Exit codes.
const (
	ExitOK            = 0
	ExitError         = 1
	ExitUsage         = 2
	ExitLoginRequired = 4
)

type app struct {
	serversFlag  string
	manifestFlag string
	login        bool
	timeout      time.Duration

	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer
	store  *auth.Store
}

// toolError means the tool ran and reported isError; output was printed.
type toolError struct{}

func (toolError) Error() string { return "tool returned an error" }

type usageError struct{ error }

// Execute runs the CLI and returns the process exit code.
func Execute(args []string) int {
	a := &app{stdin: os.Stdin, stdout: os.Stdout, stderr: os.Stderr, store: auth.NewStore()}
	root := a.rootCmd(args)
	root.SetArgs(args)
	err := root.Execute()
	if err == nil {
		return ExitOK
	}
	var lr *auth.LoginRequiredError
	var te toolError
	var ue usageError
	switch {
	case errors.As(err, &te):
		return ExitError
	case errors.As(err, &lr):
		fmt.Fprintln(a.stderr, "error:", lr)
		return ExitLoginRequired
	case errors.As(err, &ue):
		fmt.Fprintln(a.stderr, "error:", err)
		return ExitUsage
	default:
		fmt.Fprintln(a.stderr, "error:", err)
		if isCobraUsageErr(err) {
			return ExitUsage
		}
		return ExitError
	}
}

func isCobraUsageErr(err error) bool {
	msg := err.Error()
	for _, p := range []string{"unknown command", "unknown flag", "unknown shorthand", "accepts ", "requires at least", "flag needs an argument", "invalid argument"} {
		if strings.Contains(msg, p) {
			return true
		}
	}
	return false
}

func (a *app) rootCmd(args []string) *cobra.Command {
	root := &cobra.Command{
		Use:   "mcpbridge",
		Short: "Run MCP server tools from the command line",
		Long: `mcpbridge turns MCP servers into CLI commands.

  1. List servers in servers.json: {"name": {"url": "https://..."}} for remote
     servers, or {"name": {"command": "...", "args": [...]}} for local stdio ones.
  2. Run "mcpbridge sync" to fetch each server's tools into manifest.json.
  3. Run tools as "mcpbridge <server> <tool> --flag value".

Servers that use OAuth (e.g. Atlassian) need "mcpbridge login <server>" once;
tokens are stored under ` + config.TokensDir() + ` and refreshed automatically.
If a token stops working, rerun the command with --login or run
"mcpbridge login <server>" again.

Exit codes: 0 ok, 1 error, 2 usage error, 4 login required.`,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.SetOut(a.stdout)
	root.SetErr(a.stderr)
	pf := root.PersistentFlags()
	pf.StringVar(&a.serversFlag, "servers", "", "servers file (default $MCPBRIDGE_SERVERS or "+config.ServersPath("")+")")
	pf.StringVar(&a.manifestFlag, "manifest", "", "manifest file (default $MCPBRIDGE_MANIFEST or "+config.ManifestPath("")+")")
	pf.BoolVar(&a.login, "login", envBool("MCPBRIDGE_LOGIN"), "open a browser to (re)authenticate if a server rejects or lacks a token ($MCPBRIDGE_LOGIN)")
	pf.DurationVar(&a.timeout, "timeout", 60*time.Second, "timeout per server operation (extended while a browser login is in progress)")

	root.AddGroup(
		&cobra.Group{ID: "core", Title: "Commands:"},
		&cobra.Group{ID: "servers", Title: "Server tools (from the manifest):"},
	)
	for _, c := range []*cobra.Command{
		a.syncCmd(), a.listCmd(), a.describeCmd(), a.callCmd(),
		a.loginCmd(), a.logoutCmd(), a.authCmd(),
	} {
		c.GroupID = "core"
		root.AddCommand(c)
	}
	root.SetHelpCommandGroupID("core")
	root.SetCompletionCommandGroupID("core")

	// Tool commands are built from the manifest before flags are parsed, so
	// --manifest has to be found by hand.
	m, err := manifest.Load(config.ManifestPath(prescanFlag(args, "manifest")))
	if err != nil {
		fmt.Fprintln(a.stderr, "warning:", err)
	} else {
		a.addServerCmds(root, m)
	}
	return root
}

func prescanFlag(args []string, name string) string {
	for i, arg := range args {
		if arg == "--" {
			break
		}
		if v, ok := strings.CutPrefix(arg, "--"+name+"="); ok {
			return v
		}
		if arg == "--"+name && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func envBool(name string) bool {
	switch strings.ToLower(os.Getenv(name)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func (a *app) serversPath() string  { return config.ServersPath(a.serversFlag) }
func (a *app) manifestPath() string { return config.ManifestPath(a.manifestFlag) }

// opContext returns a context for one server operation.
func (a *app) opContext(parent context.Context, interactive bool) (context.Context, context.CancelFunc) {
	d := a.timeout
	if interactive && d < auth.LoginTimeout+time.Minute {
		d = auth.LoginTimeout + time.Minute
	}
	if d <= 0 {
		return context.WithCancel(parent)
	}
	return context.WithTimeout(parent, d)
}

func (a *app) connect(ctx context.Context, t mcpclient.Target, interactive bool) (*mcpclient.Session, error) {
	return mcpclient.Connect(ctx, t, mcpclient.Options{
		Store:       a.store,
		Interactive: interactive,
		Prompt:      a.stderr,
	})
}

func targetFromConfig(s config.Server) mcpclient.Target {
	return mcpclient.Target{Name: s.Name, URL: s.URL, Headers: s.Headers, Command: s.Command, Args: s.Args, Env: s.Env}
}

func targetFromManifest(s *manifest.Server) mcpclient.Target {
	return mcpclient.Target{Name: s.Name, URL: s.URL, Headers: s.Headers, Command: s.Command, Args: s.Args, Env: s.Env}
}

// target finds a server in the manifest, falling back to the servers file.
func (a *app) target(name string) (mcpclient.Target, error) {
	if m, err := manifest.Load(a.manifestPath()); err == nil {
		if s, ok := m.Servers[name]; ok && (s.URL != "" || s.Command != "") {
			return targetFromManifest(s), nil
		}
	}
	servers, err := config.LoadServers(a.serversPath())
	if err == nil {
		if s, ok := servers[name]; ok {
			if err := s.Validate(); err != nil {
				return mcpclient.Target{}, err
			}
			return targetFromConfig(s), nil
		}
	}
	return mcpclient.Target{}, usageError{fmt.Errorf("unknown server %q (not in %s or %s)", name, a.manifestPath(), a.serversPath())}
}
