package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/factory"
	"github.com/spf13/cobra"
)

func newFactoryCommand(options *commandOptions) *cobra.Command {
	root := &cobra.Command{
		Use:   "factory",
		Short: "Inspect, validate, upgrade, and migrate factory files",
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

	var apply bool
	var backupDir string
	migrate := &cobra.Command{
		Use:   "migrate [directory]",
		Short: "Preview or apply a reversible migration to factory.yaml",
		Long: "Preview converting directory-based pipelines (pipelines/ and/or presets/) into a single factory.yaml. " +
			"By default no files are changed; pass --apply to verify equivalence, preserve originals outside discovery, and switch.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var cfg config.Config
			var dir string
			var validateFn func(*factory.Factory) error
			standalone := len(args) == 1
			if standalone {
				if cmd.Flags().Changed("config") {
					return fmt.Errorf("choose a factory directory or --config, not both")
				}
				dir = args[0]
				validateFn = func(loaded *factory.Factory) error {
					return loaded.ValidateAutomations()
				}
			} else {
				var err error
				cfg, err = config.LoadConfig(options.configPath)
				if err != nil {
					return err
				}
				dir = cfg.Server.Factory
				validateFn = func(loaded *factory.Factory) error {
					return loaded.Validate(cfg.Server.EffectiveDefaultPipeline(), cfg.GitHub.Repositories)
				}
			}

			result, err := factory.Migrate(dir, factory.MigrateOptions{
				Apply:     apply,
				BackupDir: backupDir,
				Validate:  validateFn,
			})
			if err != nil {
				return err
			}

			applyCmd := buildMigrateApplyCommand(standalone, dir, cmd.Flags().Changed("config"), options.configPath, backupDir)
			printMigrateResult(options.stdout, result, applyCmd)
			return nil
		},
	}
	migrate.Flags().BoolVar(&apply, "apply", false, "apply the migration (default previews without changing files)")
	migrate.Flags().StringVar(&backupDir, "backup-dir", "", "directory outside discovery to preserve original pipeline files and manifest (default <factory>/.migration-backup)")

	root.AddCommand(upgrade, validate, migrate)
	return root
}

func buildMigrateApplyCommand(standalone bool, dir string, configChanged bool, configPath, backupDir string) string {
	parts := []string{"machinist", "factory", "migrate"}
	if standalone {
		parts = append(parts, quoteCLIArg(dir))
	} else if configChanged && configPath != "" {
		parts = append(parts, "--config", quoteCLIArg(configPath))
	}
	if strings.TrimSpace(backupDir) != "" {
		parts = append(parts, "--backup-dir", quoteCLIArg(backupDir))
	}
	parts = append(parts, "--apply")
	return strings.Join(parts, " ")
}

func quoteCLIArg(arg string) string {
	if arg == "" {
		return "''"
	}
	safe := true
	for _, r := range arg {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || strings.ContainsRune("/._-:@", r)) {
			safe = false
			break
		}
	}
	if safe {
		return arg
	}
	return "'" + strings.ReplaceAll(arg, "'", "'\"'\"'") + "'"
}

func formatMigrateManifestSummary(result factory.MigrateResult) string {
	if !result.ManifestExisted {
		return "none (manifest.yaml not present)"
	}
	if !result.ManifestUpdated {
		return "manifest.yaml unchanged"
	}
	var parts []string
	if len(result.ManifestRemovedKeys) > 0 {
		parts = append(parts, "remove "+strings.Join(result.ManifestRemovedKeys, ", "))
	}
	if result.ManifestFactoryTracked {
		parts = append(parts, "track "+factory.FactoryFileName)
	} else {
		parts = append(parts, "leave "+factory.FactoryFileName+" marked edited for review")
	}
	return "update manifest.yaml (" + strings.Join(parts, "; ") + ")"
}

func printMigrateResult(output io.Writer, result factory.MigrateResult, applyCmd string) {
	if result.AlreadyConsolidated {
		fmt.Fprintf(output, "Factory in %s is already consolidated (%s); no changes needed.\n", result.FactoryDir, result.FactoryFile)
		if result.BackupExists {
			fmt.Fprintf(output, "Migration backup is preserved at %s.\n", result.BackupDir)
			if len(result.RestoreCommands) > 0 {
				fmt.Fprintln(output, "To restore the original directory layout (for recovery or before downgrading to an older binary):")
				for _, cmd := range result.RestoreCommands {
					fmt.Fprintf(output, "  %s\n", cmd)
				}
			}
		}
		return
	}

	pipelineWord := "pipelines"
	if len(result.Pipelines) == 1 {
		pipelineWord = "pipeline"
	}

	if !result.Applied {
		fmt.Fprintf(output, "Migration preview for %s (no files changed):\n", result.FactoryDir)
		fmt.Fprintf(output, "  Sources:   %s\n", strings.Join(result.SourceFiles, ", "))
		fmt.Fprintf(output, "  Target:    %s\n", result.FactoryFile)
		fmt.Fprintf(output, "  Backup:    %s (outside discovery)\n", result.BackupDir)
		fmt.Fprintf(output, "  Pipelines: %s (%d %s)\n", strings.Join(result.Pipelines, ", "), len(result.Pipelines), pipelineWord)
		fmt.Fprintf(output, "  Manifest:  %s\n", formatMigrateManifestSummary(result))
		fmt.Fprintf(output, "  Verified:  equivalent behavior for %d %s (steps, inheritance, inputs, gates, triggers, routing, automations)\n", len(result.Pipelines), pipelineWord)
		fmt.Fprintf(output, "\nProposed %s:\n", factory.FactoryFileName)
		fmt.Fprint(output, string(result.ProposedYAML))
		if len(result.ProposedYAML) > 0 && result.ProposedYAML[len(result.ProposedYAML)-1] != '\n' {
			fmt.Fprintln(output)
		}
		fmt.Fprintln(output, "\nRecovery and downgrade:")
		fmt.Fprintf(output, "  Original pipeline files (and %s, if present) will be preserved in %s outside discovery.\n", factory.ManifestName, result.BackupDir)
		fmt.Fprintf(output, "  An older Machinist binary that does not read %s needs the original directory layout restored before downgrade:\n", factory.FactoryFileName)
		for _, cmd := range result.RestoreCommands {
			fmt.Fprintf(output, "    %s\n", cmd)
		}
		fmt.Fprintln(output, "\nPreview only; no files were changed.")
		fmt.Fprintf(output, "Run %s to apply this migration.\n", applyCmd)
		return
	}

	fmt.Fprintf(output, "Migrated %d %s in %s to %s\n", len(result.Pipelines), pipelineWord, result.FactoryDir, result.FactoryFile)
	fmt.Fprintf(output, "  Removed from discovery: %s\n", strings.Join(result.SourceFiles, ", "))
	fmt.Fprintf(output, "  Originals preserved in: %s\n", result.BackupDir)
	fmt.Fprintf(output, "  Manifest:  %s\n", formatMigrateManifestSummary(result))
	fmt.Fprintf(output, "  Validated: %s\n", result.FactoryDir)
	fmt.Fprintln(output, "\nNext steps:")
	fmt.Fprintln(output, "  1. Run `machinist factory validate` (and `machinist factory upgrade` if needed).")
	fmt.Fprintf(output, "  2. Commit %s and keep %s out of git (remove the backup once verified).\n", result.FactoryFile, result.BackupDir)
	fmt.Fprintln(output, "  3. Run `machinist reload` to load the migrated factory.")
	fmt.Fprintln(output, "\nRecovery and downgrade:")
	fmt.Fprintf(output, "  To restore the original directory layout (for recovery or before downgrading to an older Machinist binary that does not read %s), run:\n", factory.FactoryFileName)
	for _, cmd := range result.RestoreCommands {
		fmt.Fprintf(output, "    %s\n", cmd)
	}
	fmt.Fprintln(output, "  Then run `machinist factory validate` (and `machinist reload` if running).")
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
