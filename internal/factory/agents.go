package factory

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/owainlewis/machinist/internal/harness"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
)

type sandboxedStepAgent struct {
	stepIndex    int
	agent        string
	harness      string
	codexSandbox string
}

// Needs lists the harnesses a preset's agents run, sorted, so the control
// plane sends its jobs only to a runner that has them. An agent that names its
// own program is left out: a runner cannot tell whether it has that program.
func (f *Factory) Needs(preset Preset) []string {
	seen := map[string]bool{}
	for _, step := range preset.Steps {
		for _, agent := range f.stepResolvedAgents(preset.EffectiveStep(step)) {
			if agent.Program == "" {
				seen[agent.Harness] = true
			}
		}
	}
	needs := make([]string, 0, len(seen))
	for name := range seen {
		needs = append(needs, name)
	}
	sort.Strings(needs)
	return needs
}

var agentCall = regexp.MustCompile(`machinist\s+agent\s+([A-Za-z0-9][A-Za-z0-9_-]*)`)

// StepScript is one file from factory/scripts/ referenced by a step's command.
type StepScript struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// StepScripts returns the files from factory/scripts/ named by step.Run, in
// order of first appearance, ignoring shell comments.
func (f *Factory) StepScripts(step runner.Step) []StepScript {
	text := withoutComments(step.Run)
	var scripts []StepScript
	seen := map[string]bool{}
	for _, word := range strings.Fields(text) {
		path := "scripts/" + strings.TrimPrefix(word, "./")
		if seen[path] {
			continue
		}
		if content, ok := f.Files[path]; ok {
			seen[path] = true
			scripts = append(scripts, StepScript{Path: path, Content: content})
		}
	}
	return scripts
}

// StepAgents names the agents a step runs, in order, with any harness or model
// override applied, so a job can show them before it starts. It reads the
// step's command and any script from scripts/ that the command names for
// "machinist agent <name>", leaving out shell comments. A step that runs no
// agent, or one Machinist cannot see into, has none.
func (f *Factory) StepAgents(step runner.Step) []protocol.Agent {
	resolved := f.stepResolvedAgents(step)
	agents := make([]protocol.Agent, 0, len(resolved))
	for _, agent := range resolved {
		agents = append(agents, protocol.Agent{Name: agent.Name, Harness: agent.Harness, Model: agent.Model})
	}
	return agents
}

func (f *Factory) stepReferencedAgents(step runner.Step) []harness.Agent {
	if f == nil || step.Gate != nil || step.Trigger != nil {
		return nil
	}
	text := withoutComments(step.Run)
	for _, word := range strings.Fields(text) {
		if script, ok := f.Files["scripts/"+strings.TrimPrefix(word, "./")]; ok {
			text += "\n" + withoutComments(script)
		}
	}
	agents := []harness.Agent{}
	for _, match := range agentCall.FindAllStringSubmatch(text, -1) {
		if agent, ok := f.Agents[match[1]]; ok {
			agents = append(agents, agent)
		}
	}
	return agents
}

func (f *Factory) stepResolvedAgents(step runner.Step) []harness.Agent {
	referenced := f.stepReferencedAgents(step)
	agents := make([]harness.Agent, 0, len(referenced))
	for _, agent := range referenced {
		overridden, err := agent.Override(step.Harness, step.Model)
		if err != nil {
			continue
		}
		agents = append(agents, overridden)
	}
	return agents
}

func (f *Factory) hasSandboxedAgent() bool {
	if f == nil {
		return false
	}
	for _, agent := range f.Agents {
		if agent.CodexSandbox != "" {
			return true
		}
	}
	return false
}

func (f *Factory) presetSandboxedAgents(preset Preset) []sandboxedStepAgent {
	if !f.hasSandboxedAgent() {
		return nil
	}
	var refs []sandboxedStepAgent
	for i, step := range preset.Steps {
		seen := map[string]bool{}
		for _, agent := range f.stepReferencedAgents(step) {
			if agent.CodexSandbox == "" || seen[agent.Name] {
				continue
			}
			seen[agent.Name] = true
			refs = append(refs, sandboxedStepAgent{
				stepIndex:    i,
				agent:        agent.Name,
				harness:      agent.Harness,
				codexSandbox: agent.CodexSandbox,
			})
		}
	}
	return refs
}

func (f *Factory) validatePreset(preset Preset) error {
	for _, step := range preset.Steps {
		effective := preset.EffectiveStep(step)
		for _, agent := range f.stepReferencedAgents(effective) {
			if _, err := agent.Override(effective.Harness, effective.Model); err != nil {
				return fmt.Errorf("%s: step %s: agent %q: %w", preset.Name, effective.Name, agent.Name, err)
			}
		}
	}
	return nil
}

func (f *Factory) validatePresetOverrides() error {
	if !f.hasSandboxedAgent() {
		return nil
	}
	for _, name := range slices.Sorted(maps.Keys(f.Presets)) {
		preset := f.Presets[name]
		if preset.Name == "" {
			preset.Name = name
		}
		if err := f.validatePreset(preset); err != nil {
			return err
		}
	}
	return nil
}

func (f *Factory) cacheSandboxedAgents() {
	if !f.hasSandboxedAgent() {
		return
	}
	for _, name := range slices.Sorted(maps.Keys(f.Presets)) {
		preset := f.Presets[name]
		if refs := f.presetSandboxedAgents(preset); len(refs) > 0 {
			preset.sandboxedAgents = refs
			f.Presets[name] = preset
		}
	}
}

// withoutComments drops shell comments from a script: a # that starts a word,
// outside quotes, to the end of its line.
func withoutComments(script string) string {
	var out strings.Builder
	var quote rune
	escaped, comment, wordStart := false, false, true
	for _, char := range script {
		separator := false
		switch {
		case comment:
			if char != '\n' {
				continue
			}
			comment, separator = false, true
		case escaped:
			escaped = false
		case quote != 0:
			if char == quote {
				quote = 0
			} else if char == '\\' && quote == '"' {
				escaped = true
			}
		case char == '\\':
			escaped = true
		case char == '\'' || char == '"':
			quote = char
		case char == '#' && wordStart:
			comment = true
			continue
		default:
			separator = strings.ContainsRune(" \t\n;&|()", char)
		}
		wordStart = separator
		out.WriteRune(char)
	}
	return out.String()
}
