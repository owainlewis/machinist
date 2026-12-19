package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/owainlewis/machinist/internal/forge"
	"github.com/owainlewis/machinist/internal/forge/gitea"
	githubforge "github.com/owainlewis/machinist/internal/forge/github"
	"github.com/owainlewis/machinist/internal/ghclient"
	"github.com/owainlewis/machinist/internal/ship"
	"github.com/spf13/cobra"
)

// maxPRBody is the largest pull request description a step may send.
const maxPRBody = 64 << 10

// stepForge is the forge a step works on, from the site its runner was
// given, and the job's repository there.
func stepForge() (forge.Forge, string, error) {
	repository := os.Getenv("MACHINIST_REPO")
	if repository == "" {
		return nil, "", errors.New("MACHINIST_REPO is not set: run this inside a Machinist step")
	}
	site := forge.GitHub()
	if kind := os.Getenv("MACHINIST_FORGE_KIND"); kind != "" {
		var err error
		if site, err = forge.NewSite(forge.Kind(kind), os.Getenv("MACHINIST_FORGE_URL")); err != nil {
			return nil, "", err
		}
	}
	if site.IsGitHub() {
		return githubforge.New(ghclient.New()), repository, nil
	}
	token := strings.TrimSpace(os.Getenv("GH_TOKEN"))
	if token == "" {
		return nil, "", fmt.Errorf("GH_TOKEN is not set: the step needs the bot user's %s token", site.Name())
	}
	repositories, err := gitea.New(site, token, nil)
	if err != nil {
		return nil, "", err
	}
	return repositories, repository, nil
}

func newPRCommand(options *commandOptions) *cobra.Command {
	pr := &cobra.Command{
		Use:   "pr",
		Short: "Work with the job's pull request, inside a step",
		Args:  cobra.NoArgs,
	}
	var title, bodyFile string
	open := &cobra.Command{
		Use:   "open",
		Short: "Open the job's pull request, or update the one already open",
		Long: "Open a pull request from $MACHINIST_BRANCH into $MACHINIST_BASE_BRANCH, or the default branch when it is " +
			"empty, on the job's forge. When the branch already has an open pull request, replace its title and " +
			"description instead. Push the branch first. Prints the pull request's address.",
		Args: cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			body, err := readPRBody(bodyFile)
			if err != nil {
				return err
			}
			repositories, repository, err := stepForge()
			if err != nil {
				return err
			}
			opened, err := ship.OpenPR(command.Context(), ship.OpenOptions{
				Forge:      repositories,
				Repository: repository,
				Branch:     os.Getenv("MACHINIST_BRANCH"),
				Base:       os.Getenv("MACHINIST_BASE_BRANCH"),
				Title:      title,
				Body:       body,
				Log:        command.ErrOrStderr(),
			})
			if err != nil {
				return err
			}
			fmt.Fprintln(options.stdout, opened.URL)
			return nil
		},
	}
	open.Flags().StringVar(&title, "title", "", "the pull request's title (required)")
	open.Flags().StringVar(&bodyFile, "body-file", "", "a Markdown file with the pull request's description, or - for stdin")
	_ = open.MarkFlagRequired("title")
	var color, description string
	label := &cobra.Command{
		Use:   "label NAME",
		Short: "Put a label on the job's open pull request",
		Long: "Put a label on the open pull request on $MACHINIST_BRANCH, creating the label in the repository with " +
			"--color and --description when it has none. Does nothing when the branch has no open pull request.",
		Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			repositories, repository, err := stepForge()
			if err != nil {
				return err
			}
			return ship.LabelPR(command.Context(), repositories, repository, os.Getenv("MACHINIST_BRANCH"),
				forge.Label{Name: args[0], Color: color, Description: description})
		},
	}
	label.Flags().StringVar(&color, "color", "ededed", "the label's color as six hex digits, for a new label")
	label.Flags().StringVar(&description, "description", "", "the label's description, for a new label")
	pr.AddCommand(open, label)
	return pr
}

func readPRBody(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	file := os.Stdin
	if path != "-" {
		opened, err := os.Open(path)
		if err != nil {
			return "", err
		}
		defer opened.Close()
		file = opened
	}
	body, err := io.ReadAll(io.LimitReader(file, maxPRBody+1))
	if err != nil {
		return "", err
	}
	if len(body) > maxPRBody {
		return "", fmt.Errorf("the pull request description is over %d KiB", maxPRBody>>10)
	}
	return strings.TrimSpace(string(body)), nil
}
