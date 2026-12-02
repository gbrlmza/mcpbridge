package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"

	"github.com/gbrlmza/mcpbridge/internal/config"
	"github.com/gbrlmza/mcpbridge/internal/manifest"
	"github.com/gbrlmza/mcpbridge/internal/mcpclient"
)

// addServerCmds adds "mcpbridge <server> <tool>" commands from the manifest.
func (a *app) addServerCmds(root *cobra.Command, m *manifest.Manifest) {
	for _, name := range config.SortedNames(m.Servers) {
		s := m.Servers[name]
		if existing, _, err := root.Find([]string{name}); err == nil && existing != root {
			fmt.Fprintf(a.stderr, "warning: server %q clashes with a built-in command; use `mcpbridge call %s <tool>`\n", name, name)
			continue
		}
		short := fmt.Sprintf("%d tools from %s", len(s.Tools), truncate(s.Endpoint(), 80))
		if s.LastError != "" {
			short += " (last sync failed)"
		}
		sc := &cobra.Command{
			Use:     name + " <tool>",
			Short:   short,
			GroupID: "servers",
			Args:    cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				return cmd.Help()
			},
		}
		target := targetFromManifest(s)
		for _, t := range s.Tools {
			sc.AddCommand(a.toolCmd(target, t))
		}
		root.AddCommand(sc)
	}
}

func (a *app) toolCmd(target mcpclient.Target, t *mcp.Tool) *cobra.Command {
	specs := specsFromSchema(t.InputSchema)
	var jsonArg string
	var of outputFlags
	cmd := &cobra.Command{
		Use:   t.Name,
		Short: firstLine(t.Description),
		Long:  strings.TrimSpace(t.Description),
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			args, err := collectArgs(cmd.Flags(), specs, jsonArg, a.stdin)
			if err != nil {
				return usageError{err}
			}
			o, err := of.opts()
			if err != nil {
				return usageError{err}
			}
			return a.runTool(cmd, target, t.Name, args, o)
		},
	}
	registerFlags(cmd.Flags(), specs)
	cmd.Flags().StringVar(&jsonArg, "json", "", "tool arguments as a JSON object, @file or @- for stdin (flags override; string flags also accept @file/@-)")
	of.register(cmd)
	return cmd
}

// outputFlags are the output options shared by tool commands and call.
type outputFlags struct {
	raw     bool
	jq      string
	noSpill bool
}

func (f *outputFlags) register(cmd *cobra.Command) {
	cmd.Flags().BoolVar(&f.raw, "raw", false, "print the full CallToolResult as JSON")
	cmd.Flags().StringVar(&f.jq, "jq", "", "filter JSON output with a jq expression (strings print raw)")
	cmd.Flags().BoolVar(&f.noSpill, "no-spill", false, "always print the full output instead of saving large output to a temp file")
}

func (f *outputFlags) opts() (outputOpts, error) {
	code, err := compileJQ(f.jq)
	return outputOpts{raw: f.raw, jq: code, noSpill: f.noSpill}, err
}

func (a *app) runTool(cmd *cobra.Command, target mcpclient.Target, tool string, args map[string]any, o outputOpts) error {
	ctx, cancel := a.opContext(cmd.Context(), a.login)
	defer cancel()
	sess, err := a.connect(ctx, target, a.login)
	if err != nil {
		return a.timeoutHint(ctx, err)
	}
	defer sess.Close()
	res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return a.timeoutHint(ctx, sess.Auth.AsLoginRequired(err))
	}
	if err := a.writeResult(res, target.Name+"-"+tool, o); err != nil {
		return err
	}
	if res.IsError {
		return toolError{}
	}
	return nil
}

// timeoutHint explains a call that ran out of --timeout, since the bare
// "context deadline exceeded" doesn't say whose deadline it was.
func (a *app) timeoutHint(ctx context.Context, err error) error {
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return err
	}
	return fmt.Errorf("%w (mcpbridge --timeout %s reached; rerun with a larger --timeout, e.g. 3m, or narrow the request)", err, a.timeout)
}

func (a *app) callCmd() *cobra.Command {
	var jsonArg string
	var of outputFlags
	cmd := &cobra.Command{
		Use:   "call <server> <tool>",
		Short: "Call any tool with JSON arguments (works without a synced manifest)",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			target, err := a.target(args[0])
			if err != nil {
				return err
			}
			toolArgs, err := parseJSONArg(jsonArg, &argReader{stdin: a.stdin})
			if err != nil {
				return usageError{err}
			}
			o, err := of.opts()
			if err != nil {
				return usageError{err}
			}
			return a.runTool(cmd, target, args[1], toolArgs, o)
		},
	}
	cmd.Flags().StringVar(&jsonArg, "json", "", "tool arguments as a JSON object, @file or @- for stdin")
	of.register(cmd)
	return cmd
}

func (a *app) listCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list [server]",
		Short: "List synced servers, or the tools of one server",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			m, err := manifest.Load(a.manifestPath())
			if err != nil {
				return err
			}
			if len(args) == 0 {
				if asJSON {
					type row struct {
						Name, URL, Auth string
						Tools           int
						SyncedAt        time.Time
						LastError       string `json:",omitempty"`
					}
					var rows []row
					for _, n := range config.SortedNames(m.Servers) {
						s := m.Servers[n]
						rows = append(rows, row{n, s.URL, s.Auth, len(s.Tools), s.SyncedAt, s.LastError})
					}
					return printJSON(a.stdout, rows)
				}
				if len(m.Servers) == 0 {
					fmt.Fprintf(a.stderr, "manifest %s is empty; run `mcpbridge sync`\n", a.manifestPath())
					return nil
				}
				w := tabwriter.NewWriter(a.stdout, 0, 0, 2, ' ', 0)
				fmt.Fprintln(w, "SERVER\tTOOLS\tAUTH\tSYNCED\tSTATUS")
				for _, n := range config.SortedNames(m.Servers) {
					s := m.Servers[n]
					status := "ok"
					if s.LastError != "" {
						status = "error: " + firstLine(s.LastError)
					}
					synced := "never"
					if !s.SyncedAt.IsZero() {
						synced = s.SyncedAt.Local().Format(time.DateTime)
					}
					fmt.Fprintf(w, "%s\t%d\t%s\t%s\t%s\n", n, len(s.Tools), s.Auth, synced, status)
				}
				return w.Flush()
			}
			s, ok := m.Servers[args[0]]
			if !ok {
				return usageError{fmt.Errorf("server %q is not in the manifest", args[0])}
			}
			if asJSON {
				return printJSON(a.stdout, s.Tools)
			}
			w := tabwriter.NewWriter(a.stdout, 0, 0, 2, ' ', 0)
			for _, t := range s.Tools {
				fmt.Fprintf(w, "%s\t%s\n", t.Name, truncate(firstLine(t.Description), 100))
			}
			return w.Flush()
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")
	return cmd
}

func (a *app) describeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "describe <server> <tool>",
		Short: "Show a tool's description, flags and input schema",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			m, err := manifest.Load(a.manifestPath())
			if err != nil {
				return err
			}
			s, ok := m.Servers[args[0]]
			if !ok {
				return usageError{fmt.Errorf("server %q is not in the manifest", args[0])}
			}
			t := s.Tool(args[1])
			if t == nil {
				return usageError{fmt.Errorf("server %q has no tool %q", args[0], args[1])}
			}
			fmt.Fprintf(a.stdout, "%s %s\n\n%s\n\nFlags:\n", args[0], t.Name, strings.TrimSpace(t.Description))
			w := tabwriter.NewWriter(a.stdout, 0, 0, 2, ' ', 0)
			for _, sp := range specsFromSchema(t.InputSchema) {
				fmt.Fprintf(w, "  --%s\t%s\t%s\n", sp.Flag, sp.Kind, sp.usage())
			}
			w.Flush()
			schema, _ := json.MarshalIndent(t.InputSchema, "", "  ")
			fmt.Fprintf(a.stdout, "\nInput schema:\n%s\n", schema)
			return nil
		},
	}
}

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
