package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/spf13/cobra"

	"github.com/gbrlmza/mcpbridge/internal/auth"
	"github.com/gbrlmza/mcpbridge/internal/config"
	"github.com/gbrlmza/mcpbridge/internal/manifest"
	"github.com/gbrlmza/mcpbridge/internal/mcpclient"
)

func (a *app) syncCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "sync [server...]",
		Short: "Fetch tools from servers into the manifest",
		Long: `Connects to each enabled server in the servers file, lists its tools
and writes them to the manifest. With no arguments all servers are synced and
servers no longer in the servers file are removed from the manifest.

A server that fails keeps its previous tools in the manifest; the failure is
recorded in its lastError field.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			servers, err := config.LoadServers(a.serversPath())
			if errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("servers file %s not found: create it from servers.example.json", a.serversPath())
			}
			if err != nil {
				return err
			}
			m, err := manifest.Load(a.manifestPath())
			if err != nil {
				return err
			}
			names := args
			if len(names) == 0 {
				names = config.SortedNames(servers)
				for n := range m.Servers {
					if s, ok := servers[n]; !ok || !s.IsEnabled() {
						delete(m.Servers, n)
					}
				}
			}

			var failures []error
			var loginErr error
			for _, name := range names {
				s, ok := servers[name]
				switch {
				case !ok:
					failures = append(failures, fmt.Errorf("%s: not in %s", name, a.serversPath()))
					continue
				case !s.IsEnabled():
					fmt.Fprintf(a.stderr, "%-12s skipped (disabled)\n", name)
					continue
				case s.URL == "":
					failures = append(failures, fmt.Errorf("%s: missing url", name))
					fmt.Fprintf(a.stderr, "%-12s FAILED: missing url\n", name)
					continue
				}
				entry, err := a.syncOne(cmd, s)
				if err != nil {
					var lr *auth.LoginRequiredError
					if errors.As(err, &lr) {
						loginErr = lr
					}
					failures = append(failures, fmt.Errorf("%s: %w", name, err))
					fmt.Fprintf(a.stderr, "%-12s FAILED: %v\n", name, err)
					if prev, ok := m.Servers[name]; ok {
						prev.LastError = err.Error()
					} else {
						m.Servers[name] = &manifest.Server{Name: name, URL: s.URL, Headers: s.Headers, Auth: manifest.AuthNone, LastError: err.Error()}
					}
					continue
				}
				m.Servers[name] = entry
				fmt.Fprintf(a.stderr, "%-12s %d tools (auth: %s)\n", name, len(entry.Tools), entry.Auth)
			}
			if err := m.Save(a.manifestPath()); err != nil {
				return err
			}
			fmt.Fprintf(a.stderr, "manifest written to %s\n", a.manifestPath())
			if loginErr != nil {
				return loginErr
			}
			return errors.Join(failures...)
		},
	}
}

func (a *app) syncOne(cmd *cobra.Command, s config.Server) (*manifest.Server, error) {
	ctx, cancel := a.opContext(cmd.Context(), a.login)
	defer cancel()
	sess, err := a.connect(ctx, mcpclient.Target{Name: s.Name, URL: s.URL, Headers: s.Headers}, a.login)
	if err != nil {
		return nil, err
	}
	defer sess.Close()
	tools, err := sess.ListTools(ctx)
	if err != nil {
		return nil, sess.Auth.AsLoginRequired(err)
	}
	entry := &manifest.Server{
		Name:     s.Name,
		URL:      s.URL,
		Headers:  s.Headers,
		Auth:     manifest.AuthNone,
		SyncedAt: time.Now().UTC(),
		Tools:    tools,
	}
	if rec, _ := a.store.Load(s.Name); rec != nil && rec.ServerURL == s.URL {
		entry.Auth = manifest.AuthOAuth
	}
	if init := sess.InitializeResult(); init != nil {
		entry.ServerInfo = init.ServerInfo
		entry.ProtocolVersion = init.ProtocolVersion
		entry.Instructions = init.Instructions
	}
	return entry, nil
}
