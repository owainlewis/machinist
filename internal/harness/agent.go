package harness

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Agent is one agent file, factory/agents/<name>.md: YAML front matter that
// picks the harness and model, then the agent's prompt.
//
//	---
//	harness: codex
//	model: gpt-5-codex
//	---
//	Review the change on this branch...
type Agent struct {
	Name    string
	Harness string
	// Model is the model to ask for. Empty means the harness's default.
	Model string
	// Program replaces the harness's program, such as a full path. The
	// arguments stay the harness's own. Its key in the file is command.
	Program string
	// CodexSandbox opts Codex into its native workspace-write sandbox with
	// approval disabled. Empty preserves the existing harness behavior.
	CodexSandbox string
	Prompt       string
}

// AgentDefaults provides optional fallback harness and model settings for
// agents that omit them in their front matter (for example from factory.yaml's
// agent_defaults block).
type AgentDefaults struct {
	Harness string
	Model   string
}

const fence = "---\n"

// ParseAgent reads a standalone agent file without factory defaults.
func ParseAgent(name, body string) (Agent, error) {
	return ParseAgentWithDefaults(name, body, AgentDefaults{})
}

// ParseAgentWithDefaults reads an agent file and fills missing harness/model
// settings from defaults. Switching to a different harness in the agent file
// drops any incompatible default model; keeping the same harness inherits the
// default model when the agent omits model.
func ParseAgentWithDefaults(name, body string, defaults AgentDefaults) (Agent, error) {
	if defaults.Harness != "" {
		if _, ok := Find(defaults.Harness); !ok {
			return Agent{}, fmt.Errorf("default harness must be one of %s, not %q", strings.Join(Names(), ", "), defaults.Harness)
		}
	}
	body = strings.ReplaceAll(body, "\r\n", "\n")
	var (
		front          string
		prompt         string
		hasFrontMatter bool
	)
	switch {
	case strings.HasPrefix(body, fence):
		hasFrontMatter = true
		rest := strings.TrimPrefix(body, fence)
		var found bool
		switch {
		case strings.HasPrefix(rest, fence):
			front = ""
			prompt = strings.TrimPrefix(rest, fence)
			found = true
		case rest == "---":
			front = ""
			prompt = ""
			found = true
		default:
			front, prompt, found = strings.Cut(rest, "\n"+fence)
			if !found {
				front, found = strings.CutSuffix(rest, "\n---")
				if !found {
					return Agent{}, errors.New("front matter is not closed with ---")
				}
				prompt = ""
			}
		}
	case strings.HasPrefix(body, "+++\n"):
		return Agent{}, errors.New("front matter is TOML between +++ lines, and Machinist reads YAML between --- lines")
	case body == "---":
		return Agent{}, errors.New("front matter is not closed with ---")
	case defaults.Harness != "":
		prompt = body
	default:
		return Agent{}, errors.New("must start with --- YAML front matter that names its harness")
	}

	var settings struct {
		Harness      string    `yaml:"harness"`
		Model        string    `yaml:"model"`
		Command      string    `yaml:"command"`
		CodexSandbox yaml.Node `yaml:"codex_sandbox"`
	}
	if hasFrontMatter {
		decoder := yaml.NewDecoder(bytes.NewReader([]byte(front)))
		decoder.KnownFields(true)
		if err := decoder.Decode(&settings); err != nil && !errors.Is(err, io.EOF) {
			return Agent{}, fmt.Errorf("front matter: %w", err)
		}
	}
	if settings.Harness != "" {
		if _, ok := Find(settings.Harness); !ok {
			return Agent{}, fmt.Errorf("harness must be one of %s, not %q", strings.Join(Names(), ", "), settings.Harness)
		}
	}
	effHarness, effModel := MergeOverride(defaults.Harness, defaults.Model, settings.Harness, settings.Model)
	if _, ok := Find(effHarness); !ok {
		return Agent{}, fmt.Errorf("harness must be one of %s, not %q", strings.Join(Names(), ", "), effHarness)
	}
	var sandbox string
	if settings.CodexSandbox.Kind != 0 {
		if settings.CodexSandbox.Kind != yaml.ScalarNode || settings.CodexSandbox.Tag != "!!str" || settings.CodexSandbox.Value != codexWorkspaceWrite {
			return Agent{}, errors.New("codex_sandbox must be workspace-write when specified")
		}
		if effHarness != "codex" {
			return Agent{}, errors.New("codex_sandbox requires the codex harness")
		}
		sandbox = settings.CodexSandbox.Value
	}
	trimmedPrompt := strings.TrimSpace(prompt)
	if trimmedPrompt == "" {
		if hasFrontMatter {
			return Agent{}, errors.New("the prompt after the front matter is empty")
		}
		return Agent{}, errors.New("the agent prompt is empty")
	}
	return Agent{Name: name, Harness: effHarness, Model: effModel, Program: settings.Command, CodexSandbox: sandbox, Prompt: trimmedPrompt}, nil
}

// Render serializes a back into YAML front matter and prompt markdown that
// ParseAgent can parse standalone without factory defaults.
func (a Agent) Render() (string, error) {
	if _, ok := Find(a.Harness); !ok {
		return "", fmt.Errorf("harness must be one of %s, not %q", strings.Join(Names(), ", "), a.Harness)
	}
	if a.CodexSandbox != "" && (a.Harness != "codex" || a.CodexSandbox != codexWorkspaceWrite) {
		return "", errors.New("codex_sandbox requires the codex harness and workspace-write")
	}
	trimmedPrompt := strings.TrimSpace(a.Prompt)
	if trimmedPrompt == "" {
		return "", errors.New("the prompt after the front matter is empty")
	}
	front, err := yaml.Marshal(struct {
		Harness      string `yaml:"harness"`
		Model        string `yaml:"model,omitempty"`
		Command      string `yaml:"command,omitempty"`
		CodexSandbox string `yaml:"codex_sandbox,omitempty"`
	}{
		Harness:      a.Harness,
		Model:        a.Model,
		Command:      a.Program,
		CodexSandbox: a.CodexSandbox,
	})
	if err != nil {
		return "", err
	}
	return fence + string(front) + fence + trimmedPrompt + "\n", nil
}

// MergeOverride applies an override harness and/or model on top of a base
// harness and model. Switching to a different harness without naming a model
// clears the base model so a model from the previous harness is not passed to
// the new one.
func MergeOverride(baseHarness, baseModel, overHarness, overModel string) (string, string) {
	h, m := baseHarness, baseModel
	if overHarness != "" && overHarness != h {
		h = overHarness
		m = ""
	}
	if overModel != "" {
		m = overModel
	}
	return h, m
}

// Override returns a copy of the agent with harness and/or model replaced.
// When harnessName is non-empty it must name a known harness; switching to a
// different harness clears the agent file's model and custom command unless
// model is also given.
func (a Agent) Override(harnessName, model string) (Agent, error) {
	if harnessName != "" {
		if _, ok := Find(harnessName); !ok {
			return Agent{}, fmt.Errorf("harness must be one of %s, not %q", strings.Join(Names(), ", "), harnessName)
		}
		if harnessName != a.Harness {
			if a.CodexSandbox != "" {
				return Agent{}, errors.New("cannot override the harness of an agent with explicit codex_sandbox")
			}
			a.Harness = harnessName
			a.Model = ""
			a.Program = ""
		}
	}
	if model != "" {
		a.Model = model
	}
	return a, nil
}

// Command builds the agent's argv and stdin for one turn.
func (a Agent) Command(system, prompt string) ([]string, string) {
	found, _ := Find(a.Harness)
	args, stdin := found.Command(Request{System: system, Prompt: prompt, Model: a.Model, CodexWorkspaceWrite: a.CodexSandbox == codexWorkspaceWrite})
	if a.Program != "" {
		args[0] = a.Program
	}
	return args, stdin
}

// Format is the agent's harness's formatter.
func (a Agent) Format() Formatter {
	found, _ := Find(a.Harness)
	return found.Format
}
