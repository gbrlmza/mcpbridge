package cli

import (
	"fmt"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/gbrlmza/mcpbridge/internal/config"
	"github.com/gbrlmza/mcpbridge/internal/manifest"
)

func (a *app) loginCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "login <server>",
		Short: "Authenticate with a server in the browser and store the token",
		Long: `Discards any stored token for the server, then connects and runs the OAuth
browser flow. The token (and refresh token, when issued) is saved under
` + config.TokensDir() + ` and refreshed automatically on later runs.

Use this when a token has expired or been revoked. Alternatively, pass --login
to any command to log in only if the server rejects the stored token.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			target, err := a.target(args[0])
			if err != nil {
				return err
			}
			if target.IsStdio() {
				return usageError{fmt.Errorf("%s is a local (command) server; it does not use OAuth", target.Name)}
			}
			if _, err := a.store.Delete(target.Name); err != nil {
				return err
			}
			ctx, cancel := a.opContext(cmd.Context(), true)
			defer cancel()
			sess, err := a.connect(ctx, target, true)
			if err != nil {
				return err
			}
			defer sess.Close()
			if !sess.Auth.LoggedIn() {
				fmt.Fprintf(a.stderr, "%s did not ask for authentication; no token needed\n", target.Name)
			}
			return nil
		},
	}
}

func (a *app) logoutCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "logout <server>",
		Short: "Delete the stored token for a server",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			existed, err := a.store.Delete(args[0])
			if err != nil {
				return err
			}
			if existed {
				fmt.Fprintf(a.stderr, "removed token for %s\n", args[0])
			} else {
				fmt.Fprintf(a.stderr, "no stored token for %s\n", args[0])
			}
			return nil
		},
	}
}

func (a *app) authCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "auth",
		Short: "Inspect stored OAuth tokens",
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "status [server...]",
		Short: "Show stored token state per server",
		RunE: func(cmd *cobra.Command, args []string) error {
			names := args
			if len(names) == 0 {
				seen := map[string]bool{}
				if m, err := manifest.Load(a.manifestPath()); err == nil {
					for n := range m.Servers {
						seen[n] = true
					}
				}
				files, _ := filepath.Glob(filepath.Join(a.store.Dir, "*.json"))
				for _, f := range files {
					seen[strings.TrimSuffix(filepath.Base(f), ".json")] = true
				}
				names = config.SortedNames(seen)
			}
			w := tabwriter.NewWriter(a.stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "SERVER\tTOKEN\tEXPIRES\tREFRESH\tFILE")
			for _, n := range names {
				rec, err := a.store.Load(n)
				switch {
				case err != nil:
					fmt.Fprintf(w, "%s\terror: %v\t\t\t%s\n", n, err, a.store.Path(n))
				case rec == nil || rec.Token == nil:
					fmt.Fprintf(w, "%s\tnone\t\t\t\n", n)
				default:
					state, expires := "valid", "never"
					if !rec.Token.Expiry.IsZero() {
						expires = rec.Token.Expiry.Local().Format(time.DateTime)
						if time.Now().After(rec.Token.Expiry) {
							state = "expired"
						}
					}
					refresh := "no"
					if rec.Token.RefreshToken != "" {
						refresh = "yes"
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", n, state, expires, refresh, a.store.Path(n))
				}
			}
			return w.Flush()
		},
	})
	return cmd
}
