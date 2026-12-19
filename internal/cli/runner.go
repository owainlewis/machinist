package cli

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"time"

	"github.com/owainlewis/machinist/internal/agentrunner"
	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/controlplane"
	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/forge"
	"github.com/owainlewis/machinist/internal/ghclient"
	"github.com/owainlewis/machinist/internal/harness"
	"github.com/owainlewis/machinist/internal/tickets"
	"github.com/spf13/cobra"
)

func newStartCommand(options *commandOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "start",
		Short: "Start the Machinist control plane",
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			machinistConfig, err := config.LoadConfig(options.configPath)
			if err != nil {
				return err
			}
			loaded, err := factory.Load(machinistConfig.Server.Factory)
			if err != nil {
				return fmt.Errorf("load factory: %w", err)
			}
			if svc := strings.TrimSpace(os.Getenv("K_SERVICE")); svc != "" && !config.IsPostgresURL(machinistConfig.Server.Database) {
				return fmt.Errorf("refusing to start on Cloud Run (K_SERVICE=%q) with SQLite database; set %s to a PostgreSQL connection URL", svc, config.DatabaseURLEnv)
			}
			store, err := tickets.Open(machinistConfig.Server.Database)
			if err != nil {
				return err
			}
			defer store.Close()
			log := newTimestampWriter(options.stderr, time.Now)
			server, err := controlplane.New(machinistConfig, store, loaded, options.version, log)
			if err != nil {
				return err
			}
			warnNoOperatorToken := !machinistConfig.Auth.GitHub.Enabled && !hasActiveOperatorToken(command.Context(), store)
			warnNoGitHubAuth := machinistConfig.GitHub.App == nil &&
				strings.TrimSpace(os.Getenv(config.GitHubTokenEnv)) == "" &&
				strings.TrimSpace(os.Getenv("GITHUB_TOKEN")) == ""
			var cleanupState func()
			defer func() {
				if cleanupState != nil {
					cleanupState()
				}
			}()
			return server.Serve(command.Context(), func(address net.Addr) {
				cleanupState = writeControlPlaneState(machinistConfig, address)
				listenURL := controlPlaneURL(address.String(), machinistConfig.Server.TLSCert != "")
				fmt.Fprintf(log, "machinist: control plane listening on %s\n", listenURL)
				if warnNoOperatorToken {
					fmt.Fprintln(log, "machinist: hint: no operator tokens exist yet; create one to sign in with: machinist token create <name>")
				}
				if warnNoGitHubAuth {
					fmt.Fprintln(log, "machinist: warning: neither github.app nor GH_TOKEN is configured; configure github.app in config.yaml or export GH_TOKEN so GitHub operations work")
				}
			})
		},
	}
}

func hasActiveOperatorToken(ctx context.Context, store *tickets.Store) bool {
	tokens, err := store.ListTokens(ctx)
	if err != nil {
		return true
	}
	for _, token := range tokens {
		if token.RevokedAt == nil && tickets.Allows(token.Role, tickets.RoleOperator) {
			return true
		}
	}
	return false
}

func newRunnerCommand(options *commandOptions) *cobra.Command {
	root := &cobra.Command{Use: "runner", Short: "Run agents for a control plane"}
	root.AddCommand(&cobra.Command{
		Use:   "start",
		Short: "Start taking work from the control plane",
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			runnerConfig, executor, err := loadRunner(command.Context(), options)
			if err != nil {
				return err
			}
			daemon, err := agentrunner.NewDaemon(runnerConfig, executor, options.stderr)
			if err != nil {
				return err
			}
			fmt.Fprintf(options.stderr, "machinist: runner connecting to %s\n", runnerConfig.ControlPlane)
			logRunnerStartup(options.stderr, runnerConfig, daemon)
			return daemon.Run(command.Context())
		},
	})
	var repository, forgeKind, forgeURL string
	check := &cobra.Command{
		Use:   "check",
		Short: "Run one step that reaches a repository, to prove this runner works",
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			site, err := forge.NewSite(forge.Kind(forgeKind), forgeURL)
			if err != nil {
				return err
			}
			runnerConfig, executor, err := loadRunner(command.Context(), options)
			if err != nil {
				return err
			}
			return agentrunner.Check(command.Context(), executor, runnerConfig, site, repository, options.stdout)
		},
	}
	check.Flags().StringVar(&repository, "repo", "", "repository to reach, as owner/name")
	check.Flags().StringVar(&forgeKind, "forge", "", "the forge the repository is on: github (the default) or gitea, as forge.kind in the control plane's config")
	check.Flags().StringVar(&forgeURL, "forge-url", "", "the forge's address, as forge.url in the control plane's config; required for gitea")
	_ = check.MarkFlagRequired("repo")
	root.AddCommand(check)
	return root
}

func loadRunner(ctx context.Context, options *commandOptions) (config.Runner, agentrunner.Executor, error) {
	runnerConfig, err := config.LoadRunner(options.configPath)
	if err != nil {
		return config.Runner{}, nil, err
	}
	if runnerConfig.Kubernetes != nil {
		executor, err := agentrunner.NewKubernetes(runnerConfig)
		return runnerConfig, executor, err
	}
	if runnerConfig.Docker != nil {
		executor, err := agentrunner.NewDocker(ctx, runnerConfig, options.stderr)
		if err == nil {
			checkTokenScopes(ctx, options.stderr, os.Getenv)
		}
		return runnerConfig, executor, err
	}
	executor, err := agentrunner.NewLocal(runnerConfig)
	if err == nil {
		checkTokenScopes(ctx, options.stderr, os.Getenv)
	}
	return runnerConfig, executor, err
}

// checkTokenScopes warns about a classic GitHub token's scopes. It asks
// GitHub only about a token that is GitHub's: a classic token (ghp_), the
// only kind with scopes, or none, when gh uses its own GitHub login. A
// runner does not know its forge before it polls, and a Gitea token must
// never go to github.com. A failed lookup must not stop the runner.
func checkTokenScopes(ctx context.Context, stderr io.Writer, getenv func(string) string) {
	token := strings.TrimSpace(getenv("GH_TOKEN"))
	if token == "" {
		token = strings.TrimSpace(getenv("GITHUB_TOKEN"))
	}
	if token != "" && !strings.HasPrefix(token, "ghp_") {
		return
	}
	if scopes, err := ghclient.New().TokenScopes(ctx); err == nil {
		warnAboutTokenScopes(stderr, scopes)
	}
}

// warnAboutTokenScopes warns about a classic token's scopes. GitHub App and
// fine-grained tokens report no scopes, so they get no warning.
func warnAboutTokenScopes(stderr io.Writer, scopes []string) {
	if len(scopes) == 0 {
		return
	}
	var extra []string
	hasWorkflow := false
	for _, scope := range scopes {
		switch scope {
		// Classic tokens need repo for private repositories, or public_repo for
		// public ones, and workflow to push changes to .github/workflows/.
		case "repo", "public_repo":
		case "workflow":
			hasWorkflow = true
		default:
			extra = append(extra, scope)
		}
	}
	if len(extra) > 0 {
		fmt.Fprintf(stderr, "machinist: warning: the GitHub token has extra scopes: %s; use a token limited to the repositories the bot works on\n", strings.Join(extra, ", "))
	}
	if !hasWorkflow {
		fmt.Fprintln(stderr, "machinist: warning: the GitHub token has no workflow scope, so jobs cannot push changes to .github/workflows/; run gh auth refresh -s workflow")
	}
}

func logRunnerStartup(stderr io.Writer, runnerConfig config.Runner, daemon *agentrunner.Daemon) {
	harnesses, probed := daemon.InstalledHarnesses()
	harnessSummary := "unprobed (" + runnerConfig.Kind() + ")"
	if probed {
		if len(harnesses) == 0 {
			harnessSummary = "none"
		} else {
			harnessSummary = strings.Join(harnesses, ", ")
		}
	}
	labelSummary := "none"
	if len(runnerConfig.Labels) > 0 {
		labelSummary = strings.Join(runnerConfig.Labels, ", ")
	}
	fmt.Fprintf(stderr, "machinist: runner harnesses: %s; labels: %s\n", harnessSummary, labelSummary)
	if probed && len(harnesses) == 0 {
		if runnerConfig.Kind() == "local" {
			fmt.Fprintf(stderr, "machinist: warning: no agent harnesses found on PATH (checked: %s); install a supported agent CLI and ensure it is on PATH\n", strings.Join(harness.Names(), ", "))
		} else {
			fmt.Fprintf(stderr, "machinist: warning: no agent harnesses found in runner image (checked: %s); agent steps will not be scheduled to this runner\n", strings.Join(harness.Names(), ", "))
		}
	}
}
