package cli

import (
	"fmt"
	"io"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/factory"
	"github.com/spf13/cobra"
)

func newFactoryCommand(options *commandOptions) *cobra.Command {
	root := &cobra.Command{
		Use:   "factory",
		Short: "Inspect and upgrade factory files",
	}
	var force bool
	upgrade := &cobra.Command{
		Use:   "upgrade",
		Short: "Upgrade shipped factory files without overwriting your edits",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			machinistConfig, err := config.LoadConfig(options.configPath)
			if err != nil {
				return err
			}
			return upgradeFactory(machinistConfig.Server.Factory, force, options.stdout)
		},
	}
	upgrade.Flags().BoolVar(&force, "force", false, "overwrite edited files with the shipped versions")
	validate := &cobra.Command{
		Use:   "validate [directory]",
		Short: "Check factory files offline without running any steps",
		Long: "Check the factory from config.yaml, including the default pipeline and automation repositories. " +
			"Pass a directory to check factory files alone, without loading config.yaml.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var cfg config.Config
			var dir string
			if len(args) == 1 {
				if cmd.Flags().Changed("config") {
					return fmt.Errorf("choose a factory directory or --config, not both")
				}
				dir = args[0]
			} else {
				var err error
				cfg, err = config.LoadConfig(options.configPath)
				if err != nil {
					return err
				}
				dir = cfg.Server.Factory
			}
			loaded, err := factory.Load(dir)
			if err != nil {
				return fmt.Errorf("load factory %s: %w", dir, err)
			}
			if len(args) == 0 {
				err = loaded.Validate(cfg.Server.EffectiveDefaultPipeline(), cfg.GitHub.Repositories)
			} else {
				err = loaded.ValidateAutomations()
			}
			if err != nil {
				return fmt.Errorf("validate factory %s: %w", dir, err)
			}
			fmt.Fprintf(options.stdout, "Valid factory files in %s\n", dir)
			return nil
		},
	}
	root.AddCommand(upgrade, validate)
	return root
}

func upgradeFactory(directory string, force bool, output io.Writer) error {
	result, err := factory.Upgrade(directory, force)
	if err != nil {
		return err
	}
	if len(result.Entries) == 0 {
		fmt.Fprintln(output, "factory is up to date")
		return nil
	}
	changed := 0
	skipped := 0
	for _, entry := range result.Entries {
		switch entry.Action {
		case factory.ActionUpdated:
			changed++
			fmt.Fprintf(output, "updated %s\n", entry.Path)
		case factory.ActionCreated:
			changed++
			fmt.Fprintf(output, "created %s\n", entry.Path)
		case factory.ActionSkipped:
			skipped++
			fmt.Fprintf(output, "skipped %s (edited locally; pass --force to overwrite)\n", entry.Path)
			if entry.Diff != "" {
				fmt.Fprint(output, entry.Diff)
			}
		}
	}
	if changed > 0 {
		fmt.Fprintln(output, "Run machinist reload to load the updated factory.")
	}
	if skipped > 0 {
		noun := "edited files were"
		if skipped == 1 {
			noun = "edited file was"
		}
		fmt.Fprintf(output, "%d %s kept; review the diff above or run machinist factory upgrade --force to overwrite.\n", skipped, noun)
	}
	return nil
}
