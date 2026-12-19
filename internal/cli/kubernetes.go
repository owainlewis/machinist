package cli

import (
	"errors"
	"fmt"
	"net/netip"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/dockerrunner"
	"github.com/owainlewis/machinist/internal/kuberunner"
	"github.com/spf13/cobra"
)

func newKubernetesCommand(options *commandOptions) *cobra.Command {
	root := &cobra.Command{Use: "kubernetes", Short: "Manage the operator's Kubernetes runner"}
	var print bool
	install := &cobra.Command{Use: "install", Short: "Install the private gVisor runner namespace and restricted egress proxy", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		cfg, err := config.LoadRunner(options.configPath)
		if err != nil {
			return err
		}
		if cfg.Kubernetes == nil {
			return errors.New("runner.yaml has no kubernetes: section configured; see docs/runners.md#kubernetes-runner")
		}
		connector := kuberunner.Connector{Config: *cfg.Kubernetes}
		if print {
			return connector.PrintInstall(options.stdout)
		}
		return connector.Install(cmd.Context())
	}}
	install.Flags().BoolVar(&print, "print", false, "write the objects as YAML instead of applying them, for GitOps tools such as Flux")
	root.AddCommand(install)
	return root
}

func newSandboxCommand(options *commandOptions) *cobra.Command {
	root := &cobra.Command{Use: "sandbox", Hidden: true}
	root.AddCommand(&cobra.Command{Use: "receive", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error { return kuberunner.Receive(options.stdin, "/exchange") }})
	root.AddCommand(&cobra.Command{Use: "token", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error { return kuberunner.ReceiveToken(options.stdin, "/exchange") }})
	root.AddCommand(&cobra.Command{Use: "prepare", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		return kuberunner.Prepare(cmd.Context(), "/exchange", kuberunner.SourceDirectory)
	}})
	root.AddCommand(&cobra.Command{Use: "run", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		return kuberunner.Sandbox(cmd.Context(), "/exchange", kuberunner.SourceDirectory, "/home/agent")
	}})
	root.AddCommand(&cobra.Command{Use: "docker", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		return dockerrunner.Sandbox(cmd.Context(), dockerrunner.ExchangeDirectory, dockerrunner.WorkDirectory, dockerrunner.HomeDirectory)
	}})
	var allowed, networks []string
	proxy := &cobra.Command{Use: "proxy", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		prefixes := make([]netip.Prefix, 0, len(networks))
		for _, network := range networks {
			prefix, err := netip.ParsePrefix(network)
			if err != nil {
				return fmt.Errorf("--allow-network %q: %w", network, err)
			}
			prefixes = append(prefixes, prefix)
		}
		return kuberunner.ServeProxy(cmd.Context(), ":3128", allowed, prefixes)
	}}
	proxy.Flags().StringSliceVar(&allowed, "allow", nil, "Exact HTTPS destinations allowed by the operator")
	proxy.Flags().StringSliceVar(&networks, "allow-network", nil, "Private address ranges the allowed destinations may resolve to")
	root.AddCommand(proxy)
	return root
}
