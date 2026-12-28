// Package factory loads a team's presets and automations from files.
package factory

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/harness"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
	"github.com/owainlewis/machinist/internal/triggers"
	"go.yaml.in/yaml/v3"
)

const (
	maxFileBytes = 1 << 20
	// MaxInputBytes caps the UTF-8 byte length of a preset input default or value.
	MaxInputBytes = 1024
	// MaxGateMessageBytes caps the UTF-8 byte length of a gate's message.
	MaxGateMessageBytes = 1024
	// ReservedInputRepo is the built-in repo variable, which presets cannot redeclare.
	ReservedInputRepo = "repo"
)

var (
	validName      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)
	validInputName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
)

// ValidName reports whether name is a valid preset, agent, step, or automation name.
func ValidName(name string) bool { return validName.MatchString(name) }

// ValidInputName reports whether name is a valid preset input name.
func ValidInputName(name string) bool { return validInputName.MatchString(name) }

// ValidateInputValue checks that an input default or runtime value is valid UTF-8,
// contains no NUL bytes, and is at most MaxInputBytes bytes long.
func ValidateInputValue(name, value string) error {
	if strings.ContainsRune(value, '\x00') {
		return fmt.Errorf("var %q must not contain NUL bytes", name)
	}
	if !utf8.ValidString(value) {
		return fmt.Errorf("var %q must be valid UTF-8", name)
	}
	if len(value) > MaxInputBytes {
		return fmt.Errorf("var %q must be at most %d bytes", name, MaxInputBytes)
	}
	return nil
}

// Input is one declared variable on a preset. A nil Default means the input is
// required; a non-nil Default (including empty string) makes it optional.
type Input struct {
	Description string  `json:"description,omitempty"`
	Default     *string `json:"default,omitempty"`
}

// Required reports whether this input must be supplied by the caller.
func (in Input) Required() bool { return in.Default == nil }

func cloneInput(in Input) Input {
	copied := Input{Description: in.Description}
	if in.Default != nil {
		value := *in.Default
		copied.Default = &value
	}
	return copied
}

func cloneInputs(inputs map[string]Input) map[string]Input {
	if len(inputs) == 0 {
		return nil
	}
	copied := make(map[string]Input, len(inputs))
	for name, in := range inputs {
		copied[name] = cloneInput(in)
	}
	return copied
}

// TriggerSpec describes a downstream preset triggered automatically (such as on_merge).
type TriggerSpec struct {
	Preset string            `json:"preset"`
	Vars   map[string]string `json:"vars,omitempty"`
}

func cloneTriggerSpec(spec TriggerSpec) TriggerSpec {
	copied := TriggerSpec{Preset: spec.Preset}
	if len(spec.Vars) > 0 {
		copied.Vars = maps.Clone(spec.Vars)
	}
	return copied
}

func cloneTriggerSpecs(specs []TriggerSpec) []TriggerSpec {
	if len(specs) == 0 {
		return nil
	}
	copied := make([]TriggerSpec, len(specs))
	for i, spec := range specs {
		copied[i] = cloneTriggerSpec(spec)
	}
	return copied
}

// Preset is a straight list of steps. Every job of a preset runs the same
// steps, in order, in one empty workspace.
type Preset struct {
	Name string
	// Description says in a sentence what a job on this preset does. The New
	// job form shows it under the preset picker.
	Description string
	// Extends is the base preset this preset inherited from, if any.
	Extends string
	// Timeout covers all steps together. Zero means the server's run deadline.
	Timeout time.Duration
	// Harness and Model override every agent invoked in this preset unless a
	// step sets its own override.
	Harness string
	Model   string
	// RunsOn names the runner labels a host must advertise to claim jobs of
	// this preset. Empty matches any runner.
	RunsOn []string
	// Inputs are the named parameters this preset accepts, injected into steps
	// as MACHINIST_INPUT_<UPPER(NAME)>.
	Inputs map[string]Input
	// OnMerge lists downstream presets started automatically once a job's pull
	// request merges.
	OnMerge []TriggerSpec
	// Scorers lists the post-completion scorer reference (at most one) resolved
	// for a consolidated pipeline. Empty means scoring is off.
	Scorers []string
	Steps   []runner.Step

	// inheritedNonEmpty records optional inputs on this preset that are
	// inherited (directly or across a chained trigger/on_merge graph) to
	// satisfy a downstream preset's required input, mapped to the downstream
	// preset name that requires it. Such inputs may be omitted (using their
	// non-empty default) but cannot be given an empty string value.
	inheritedNonEmpty map[string]string
	nonEmptyComputed  bool

	// sandboxedAgents records agents with explicit codex_sandbox invoked by
	// steps of this preset so ValidateOverride can reject cross-harness
	// overrides without holding a reference to the Factory.
	sandboxedAgents []sandboxedStepAgent
}

// RequiredInputs returns the sorted names of inputs that have no default.
func (p Preset) RequiredInputs() []string {
	var required []string
	for name, in := range p.Inputs {
		if in.Required() {
			required = append(required, name)
		}
	}
	sort.Strings(required)
	return required
}

type emptyInheritedVar struct {
	name   string
	target string
}

// ResolveVars validates provided preset input vars (excluding built-in repo)
// against p.Inputs, checks value limits, rejects unknown or missing required
// inputs (as well as empty values for optional inputs inherited to satisfy a
// downstream trigger or on_merge required input), and applies defaults. It
// returns nil when the preset declares no inputs.
func (p Preset) ResolveVars(provided map[string]string) (map[string]string, error) {
	var unknown []string
	for name := range provided {
		if _, ok := p.Inputs[name]; !ok {
			unknown = append(unknown, name)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return nil, fmt.Errorf("unknown vars: %s", strings.Join(unknown, ", "))
	}
	for _, name := range slices.Sorted(maps.Keys(provided)) {
		if err := ValidateInputValue(name, provided[name]); err != nil {
			return nil, err
		}
	}
	if len(p.Inputs) == 0 {
		return nil, nil
	}
	var missing []string
	var emptyInherited []emptyInheritedVar
	resolved := make(map[string]string, len(p.Inputs))
	for _, name := range slices.Sorted(maps.Keys(p.Inputs)) {
		spec := p.Inputs[name]
		value, ok := provided[name]
		if ok {
			if spec.Required() && value == "" {
				missing = append(missing, name)
				continue
			}
			if value == "" {
				if target, nonEmpty := p.inheritedNonEmpty[name]; nonEmpty {
					emptyInherited = append(emptyInherited, emptyInheritedVar{name: name, target: target})
					continue
				}
			}
			resolved[name] = value
			continue
		}
		if spec.Required() {
			missing = append(missing, name)
			continue
		}
		def := *spec.Default
		if def == "" {
			if target, nonEmpty := p.inheritedNonEmpty[name]; nonEmpty {
				emptyInherited = append(emptyInherited, emptyInheritedVar{name: name, target: target})
				continue
			}
		}
		resolved[name] = def
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("missing required vars: %s", strings.Join(missing, ", "))
	}
	if len(emptyInherited) > 0 {
		if len(emptyInherited) == 1 {
			e := emptyInherited[0]
			if e.target != "" {
				return nil, fmt.Errorf("var %q must not be empty (required by downstream pipeline %q)", e.name, e.target)
			}
			return nil, fmt.Errorf("var %q must not be empty", e.name)
		}
		parts := make([]string, len(emptyInherited))
		for i, e := range emptyInherited {
			if e.target != "" {
				parts[i] = fmt.Sprintf("%q (required by downstream pipeline %q)", e.name, e.target)
			} else {
				parts[i] = fmt.Sprintf("%q", e.name)
			}
		}
		return nil, fmt.Errorf("vars must not be empty: %s", strings.Join(parts, ", "))
	}
	return resolved, nil
}

func cloneGate(gate *runner.Gate) *runner.Gate {
	if gate == nil {
		return nil
	}
	copied := *gate
	return &copied
}

func cloneTrigger(trigger *runner.Trigger) *runner.Trigger {
	if trigger == nil {
		return nil
	}
	copied := runner.Trigger{Preset: trigger.Preset}
	if len(trigger.Vars) > 0 {
		copied.Vars = maps.Clone(trigger.Vars)
	}
	return &copied
}

// EffectiveStep returns step with preset-level harness and model overrides
// applied when the step does not override them itself.
func (p Preset) EffectiveStep(step runner.Step) runner.Step {
	step.Gate = cloneGate(step.Gate)
	step.Trigger = cloneTrigger(step.Trigger)
	if step.Gate != nil || step.Trigger != nil {
		return step
	}
	step.Harness, step.Model = harness.MergeOverride(p.Harness, p.Model, step.Harness, step.Model)
	return step
}

// WithOverride returns a copy of p with run-level harness and model overrides
// applied on top of every step's effective override.
func (p Preset) WithOverride(harnessName, model string) Preset {
	if harnessName == "" && model == "" {
		return p
	}
	overridden := p
	// Every step's effective harness/model is materialized below; clear the
	// preset-level defaults so subsequent EffectiveStep calls do not reapply a
	// preset model onto a step whose model was cleared by a harness switch.
	overridden.Harness, overridden.Model = "", ""
	overridden.OnMerge = cloneTriggerSpecs(p.OnMerge)
	overridden.Scorers = slices.Clone(p.Scorers)
	if len(p.inheritedNonEmpty) > 0 {
		overridden.inheritedNonEmpty = maps.Clone(p.inheritedNonEmpty)
	}
	if len(p.sandboxedAgents) > 0 {
		overridden.sandboxedAgents = slices.Clone(p.sandboxedAgents)
	}
	overridden.Steps = make([]runner.Step, len(p.Steps))
	for index, step := range p.Steps {
		effective := p.EffectiveStep(step)
		if effective.Gate == nil && effective.Trigger == nil {
			effective.Harness, effective.Model = harness.MergeOverride(effective.Harness, effective.Model, harnessName, model)
		}
		overridden.Steps[index] = effective
	}
	return overridden
}

// ValidateOverride checks that harnessName is valid and does not switch the
// harness of any step invoking an agent with an explicit codex_sandbox.
func (p Preset) ValidateOverride(harnessName, model string) error {
	if err := ValidateHarnessOverride(harnessName); err != nil {
		return err
	}
	if len(p.sandboxedAgents) == 0 {
		return nil
	}
	overridden := p.WithOverride(harnessName, model)
	for _, ref := range p.sandboxedAgents {
		if ref.stepIndex < 0 || ref.stepIndex >= len(overridden.Steps) {
			continue
		}
		step := overridden.EffectiveStep(overridden.Steps[ref.stepIndex])
		agent := harness.Agent{Name: ref.agent, Harness: ref.harness, CodexSandbox: ref.codexSandbox}
		if _, err := agent.Override(step.Harness, step.Model); err != nil {
			return fmt.Errorf("step %s: agent %q: %w", step.Name, ref.agent, err)
		}
	}
	return nil
}

type Automation struct {
	Name       string
	Repo       string
	BaseBranch string
	Preset     string
	Harness    string
	Model      string
	RunsOn     []string
	Vars       map[string]string
	Prompt     string
	Cron       *triggers.Cron
}

type Factory struct {
	// Layout records whether pipelines were loaded from factory.yaml
	// (LayoutConsolidated) or from pipelines/ and presets/ (LayoutDirectory).
	Layout Layout
	// SchemaVersion is the schema_version from factory.yaml, or empty for
	// directory-based factories.
	SchemaVersion string
	// Name and Description are optional display metadata from factory.yaml.
	Name        string
	Description string
	// AgentDefaults holds optional factory-wide fallback harness and model
	// settings from factory.yaml.
	AgentDefaults harness.AgentDefaults
	// PipelineSources maps each pipeline name to its file path relative to the
	// factory directory (such as "factory.yaml", "pipelines/default.yaml", or
	// "presets/legacy.yaml").
	PipelineSources map[string]string
	Presets         map[string]Preset
	Automations     []Automation
	// Agents are agents/*.md by name. A step with agent: <name> runs one.
	Agents map[string]harness.Agent
	// Scorers are scorers/*.md by file stem when scorer loading is enabled for
	// a consolidated factory.
	Scorers map[string]Scorer
	// Files are agents/*.md, prompts/*.md and scripts/*, by path. Every run
	// carries them into its control directory, where steps read them.
	Files map[string]string
	// Updates lists shipped factory files that are out of date, edited against
	// an older shipped version, or missing from the factory directory.
	Updates []FileUpdate
}

// EffectiveLayout returns the factory's layout, inferring it for Factory values
// constructed directly in memory without Load.
func (f *Factory) EffectiveLayout() Layout {
	if f == nil {
		return LayoutNone
	}
	if f.Layout != LayoutNone {
		return f.Layout
	}
	if f.SchemaVersion != "" {
		return LayoutConsolidated
	}
	if len(f.Presets) > 0 {
		return LayoutDirectory
	}
	return LayoutNone
}

// PipelineSource returns the file path relative to the factory directory where
// pipeline name is defined (for example "factory.yaml" or
// "pipelines/default.yaml"), or empty if the pipeline is not in the factory.
func (f *Factory) PipelineSource(name string) string {
	if f == nil {
		return ""
	}
	if src := f.PipelineSources[name]; src != "" {
		return src
	}
	if _, ok := f.Presets[name]; !ok {
		return ""
	}
	if f.EffectiveLayout() == LayoutConsolidated {
		return FactoryFileName
	}
	return "pipelines/" + name + ".yaml"
}

// Every run carries the factory's files, so they share one size limit.
const maxFactoryFiles = 4 << 20

// Load reads and validates a factory directory.
func Load(directory string) (*Factory, error) {
	factory := &Factory{Presets: map[string]Preset{}, Agents: map[string]harness.Agent{}}
	layout, _, err := detectPipelineLayout(directory)
	if err != nil {
		return nil, fmt.Errorf("pipeline: %w", err)
	}
	var parsedFactory *parsedFactoryFile
	if layout == LayoutConsolidated {
		body, err := readFile(filepath.Join(directory, FactoryFileName))
		if err != nil {
			return nil, fmt.Errorf("pipeline: %w", err)
		}
		parsedFactory, err = decodeFactoryFile(body)
		if err != nil {
			return nil, fmt.Errorf("pipeline: %w", err)
		}
		factory.Layout = LayoutConsolidated
		factory.SchemaVersion = parsedFactory.meta.schemaVersion
		factory.Name = parsedFactory.meta.name
		factory.Description = parsedFactory.meta.description
		factory.AgentDefaults = parsedFactory.meta.agentDefaults
	}
	rawAgents := map[string]string{}
	if err := eachFile(filepath.Join(directory, "agents"), "*.md", func(name, body string) error {
		agent, err := harness.ParseAgentWithDefaults(name, body, factory.AgentDefaults)
		if err != nil {
			return err
		}
		factory.Agents[name] = agent
		rawAgents[name] = body
		return nil
	}); err != nil {
		return nil, fmt.Errorf("agent: %w", err)
	}
	var rawPresets map[string]rawPreset
	pipelineSources := map[string]string{}
	switch layout {
	case LayoutConsolidated:
		scorers, err := loadScorers(directory)
		if err != nil {
			return nil, fmt.Errorf("scorer: %w", err)
		}
		factory.Scorers = scorers
		parsed, err := buildConsolidatedPresets(parsedFactory.decoded.Pipelines, factory.Agents, factory.Scorers)
		if err != nil {
			return nil, fmt.Errorf("pipeline: %w", err)
		}
		rawPresets = parsed
		for name := range parsed {
			pipelineSources[name] = FactoryFileName
		}
	default:
		for _, subdir := range []string{"pipelines", "presets"} {
			if old, _ := filepath.Glob(filepath.Join(directory, subdir, "*.toml")); len(old) > 0 {
				return nil, fmt.Errorf("pipeline: %s is TOML, and Machinist now reads YAML. Rewrite it as %s", old[0], strings.TrimSuffix(old[0], ".toml")+".yaml")
			}
		}
		rawPresets = map[string]rawPreset{}
		for _, subdir := range []string{"pipelines", "presets"} {
			if err := eachFile(filepath.Join(directory, subdir), "*.yaml", func(name, body string) error {
				relPath := subdir + "/" + name + ".yaml"
				if prev, exists := pipelineSources[name]; exists {
					return fmt.Errorf("duplicate pipeline %q defined in both %s and %s", name, prev, relPath)
				}
				preset, err := parsePreset(name, body, factory.Agents)
				if err != nil {
					return err
				}
				rawPresets[name] = preset
				pipelineSources[name] = relPath
				return nil
			}); err != nil {
				return nil, fmt.Errorf("pipeline: %w", err)
			}
		}
		if len(rawPresets) == 0 {
			return nil, fmt.Errorf("factory %s has no pipelines", directory)
		}
		factory.Layout = LayoutDirectory
	}
	factory.PipelineSources = pipelineSources
	presets, err := resolvePresets(rawPresets)
	if err != nil {
		if layout == LayoutConsolidated {
			return nil, fmt.Errorf("pipeline: %s: %w", FactoryFileName, err)
		}
		return nil, fmt.Errorf("pipeline: %w", err)
	}
	factory.Presets = presets
	files, err := loadFiles(directory, factory.Agents, rawAgents)
	if err != nil {
		return nil, err
	}
	factory.Files = files
	if err := factory.validatePresetOverrides(); err != nil {
		if layout == LayoutConsolidated {
			return nil, fmt.Errorf("pipeline: %s: %w", FactoryFileName, err)
		}
		return nil, fmt.Errorf("pipeline: %w", err)
	}
	factory.cacheSandboxedAgents()
	if err := eachFile(filepath.Join(directory, "automations"), "*.md", func(name, body string) error {
		automation, err := parseAutomation(name, body)
		if err != nil {
			return err
		}
		factory.Automations = append(factory.Automations, automation)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("automation: %w", err)
	}
	updates, err := Check(directory)
	if err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	factory.Updates = updates
	return factory, nil
}

// loadFiles reads the agents, prompts and scripts that steps use. When
// factory.yaml agent_defaults supplied or altered an agent's harness or model,
// the shipped agents/<name>.md copy is materialized with those resolved values
// so separate runners can parse it without factory.yaml.
func loadFiles(directory string, agents map[string]harness.Agent, rawAgents map[string]string) (map[string]string, error) {
	files := map[string]string{}
	total := 0
	for _, kind := range []struct{ directory, pattern string }{{"agents", "*.md"}, {"prompts", "*.md"}, {"scripts", "*"}} {
		paths, err := filepath.Glob(filepath.Join(directory, kind.directory, kind.pattern))
		if err != nil {
			return nil, err
		}
		for _, path := range paths {
			relative := kind.directory + "/" + filepath.Base(path)
			if !runner.FilePath.MatchString(relative) {
				return nil, fmt.Errorf("%s: invalid file name", relative)
			}
			var body string
			if kind.directory == "agents" {
				name := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
				raw, hasRaw := rawAgents[name]
				if hasRaw {
					body = raw
				} else {
					var err error
					body, err = readFile(path)
					if err != nil {
						return nil, fmt.Errorf("%s: %w", relative, err)
					}
				}
				if agent, ok := agents[name]; ok {
					standalone, err := harness.ParseAgent(name, body)
					if err != nil || standalone != agent {
						rendered, err := agent.Render()
						if err != nil {
							return nil, fmt.Errorf("%s: %w", relative, err)
						}
						body = rendered
					}
				}
			} else {
				var err error
				body, err = readFile(path)
				if err != nil {
					return nil, fmt.Errorf("%s: %w", relative, err)
				}
			}
			total += len(body)
			if total > maxFactoryFiles {
				return nil, fmt.Errorf("agents, prompts and scripts must add up to less than %d MiB", maxFactoryFiles>>20)
			}
			files[relative] = body
		}
	}
	return files, nil
}

// Preset finds a pipeline by name.
func (f *Factory) Preset(name string) (Preset, bool) {
	if f == nil {
		return Preset{}, false
	}
	preset, ok := f.Presets[name]
	if !ok {
		return Preset{}, false
	}
	if !preset.nonEmptyComputed && len(preset.Inputs) > 0 && hasTriggers(preset) {
		preset.inheritedNonEmpty = f.computeInheritedNonEmpty(name)
		preset.nonEmptyComputed = true
	}
	if len(preset.sandboxedAgents) == 0 && f.hasSandboxedAgent() {
		preset.sandboxedAgents = f.presetSandboxedAgents(preset)
	}
	return preset, true
}

// Pipeline finds a pipeline by name.
func (f *Factory) Pipeline(name string) (Preset, bool) {
	return f.Preset(name)
}

func hasTriggers(p Preset) bool {
	if len(p.OnMerge) > 0 {
		return true
	}
	for _, step := range p.Steps {
		if step.Trigger != nil {
			return true
		}
	}
	return false
}

// computeInheritedNonEmpty computes inheritedNonEmpty for a preset on a Factory
// constructed directly in Go rather than via Load. It reads f.Presets without
// mutating it so concurrent Preset calls remain race-free.
func (f *Factory) computeInheritedNonEmpty(name string) map[string]string {
	memo := make(map[string]map[string]string)
	visiting := make(map[string]bool)
	var nonEmptyFor func(presetName string) map[string]string
	nonEmptyFor = func(presetName string) map[string]string {
		if cached, ok := memo[presetName]; ok {
			return cached
		}
		if visiting[presetName] {
			return nil
		}
		preset, ok := f.Presets[presetName]
		if !ok {
			return nil
		}
		visiting[presetName] = true
		required := make(map[string]string)
		targetLabel := preset.Name
		if targetLabel == "" {
			targetLabel = presetName
		}
		for _, req := range preset.RequiredInputs() {
			required[req] = targetLabel
		}
		for _, edge := range presetTriggerEdges(preset) {
			targetNonEmpty := nonEmptyFor(edge.target)
			for _, req := range slices.Sorted(maps.Keys(targetNonEmpty)) {
				if _, provided := edge.vars[req]; provided {
					continue
				}
				if _, inherited := preset.Inputs[req]; !inherited {
					continue
				}
				if _, exists := required[req]; !exists {
					required[req] = targetNonEmpty[req]
				}
			}
		}
		visiting[presetName] = false
		memo[presetName] = required
		return required
	}

	preset := f.Presets[name]
	required := nonEmptyFor(name)
	var inherited map[string]string
	for _, req := range slices.Sorted(maps.Keys(required)) {
		if in, ok := preset.Inputs[req]; ok && !in.Required() {
			if inherited == nil {
				inherited = make(map[string]string)
			}
			inherited[req] = required[req]
		}
	}
	return inherited
}

func parseDuration(field, value string) (time.Duration, error) {
	if value == "" {
		return 0, nil
	}
	duration, err := time.ParseDuration(value)
	if err != nil || duration <= 0 {
		return 0, fmt.Errorf("%s must be a positive duration such as 30m, not %q", field, value)
	}
	return duration, nil
}

type rawPreset struct {
	name        string
	extends     string
	description string
	timeout     time.Duration
	harness     string
	model       string
	runsOn      []string
	hasRunsOn   bool
	inputs      map[string]Input
	onMerge     []TriggerSpec
	hasOnMerge  bool
	scorers     []string
	hasScorers  bool
	steps       []rawStep
}

type rawGate struct {
	message       string
	hasMessage    bool
	timeoutMillis int64
	hasTimeout    bool
	details       string
	hasDetails    bool
}

type rawGateYAML struct {
	set        bool
	message    string
	hasMessage bool
	timeout    string
	hasTimeout bool
	details    string
	hasDetails bool
}

func (g *rawGateYAML) UnmarshalYAML(value *yaml.Node) error {
	g.set = true
	switch value.Kind {
	case yaml.ScalarNode:
		if value.Tag != "!!str" {
			return fmt.Errorf("line %d: gate must be a message string or mapping", value.Line)
		}
		g.message = value.Value
		g.hasMessage = true
		return nil
	case yaml.MappingNode:
		for i := 0; i < len(value.Content); i += 2 {
			keyNode := value.Content[i]
			valNode := value.Content[i+1]
			if keyNode.Kind != yaml.ScalarNode {
				return fmt.Errorf("line %d: gate key must be a string", keyNode.Line)
			}
			switch keyNode.Value {
			case "message":
				if g.hasMessage {
					return fmt.Errorf("line %d: duplicate gate key %q", keyNode.Line, keyNode.Value)
				}
				if valNode.Kind != yaml.ScalarNode || valNode.Tag != "!!str" {
					return fmt.Errorf("line %d: gate message must be a string", valNode.Line)
				}
				g.message = valNode.Value
				g.hasMessage = true
			case "timeout":
				if g.hasTimeout {
					return fmt.Errorf("line %d: duplicate gate key %q", keyNode.Line, keyNode.Value)
				}
				if valNode.Kind != yaml.ScalarNode || (valNode.Tag != "!!str" && valNode.Tag != "!!null") {
					return fmt.Errorf("line %d: gate timeout must be a duration string", valNode.Line)
				}
				if valNode.Tag != "!!null" {
					g.timeout = valNode.Value
				}
				g.hasTimeout = true
			case "details":
				if g.hasDetails {
					return fmt.Errorf("line %d: duplicate gate key %q", keyNode.Line, keyNode.Value)
				}
				if valNode.Kind != yaml.ScalarNode || (valNode.Tag != "!!str" && valNode.Tag != "!!null") {
					return fmt.Errorf("line %d: gate details must be a filename string", valNode.Line)
				}
				if valNode.Tag != "!!null" {
					g.details = valNode.Value
				}
				g.hasDetails = true
			default:
				return fmt.Errorf("unknown key gate.%s on line %d", keyNode.Value, keyNode.Line)
			}
		}
		return nil
	default:
		return fmt.Errorf("line %d: gate must be a message string or mapping", value.Line)
	}
}

type rawTrigger struct {
	preset    string
	hasPreset bool
	vars      map[string]string
	hasVars   bool
}

func cloneRawTrigger(trigger *rawTrigger) *rawTrigger {
	if trigger == nil {
		return nil
	}
	copied := *trigger
	if len(trigger.vars) > 0 {
		copied.vars = maps.Clone(trigger.vars)
	}
	return &copied
}

type rawTriggerYAML struct {
	set       bool
	preset    string
	hasPreset bool
	vars      map[string]string
	hasVars   bool
}

func unmarshalTriggerMapping(value *yaml.Node, fieldName string) (preset string, hasPreset bool, vars map[string]string, hasVars bool, err error) {
	var hasPipelineKey, hasPresetKey bool
	for i := 0; i < len(value.Content); i += 2 {
		keyNode := value.Content[i]
		valNode := value.Content[i+1]
		if keyNode.Kind != yaml.ScalarNode {
			return "", false, nil, false, fmt.Errorf("line %d: %s key must be a string", keyNode.Line, fieldName)
		}
		switch keyNode.Value {
		case "pipeline":
			if hasPipelineKey {
				return "", false, nil, false, fmt.Errorf("line %d: duplicate %s key %q", keyNode.Line, fieldName, keyNode.Value)
			}
			if hasPresetKey {
				return "", false, nil, false, fmt.Errorf("line %d: %s cannot set both pipeline and preset", keyNode.Line, fieldName)
			}
			if valNode.Kind != yaml.ScalarNode || valNode.Tag != "!!str" {
				return "", false, nil, false, fmt.Errorf("line %d: %s pipeline must be a string", valNode.Line, fieldName)
			}
			preset = valNode.Value
			hasPipelineKey = true
			hasPreset = true
		case "preset":
			if hasPresetKey {
				return "", false, nil, false, fmt.Errorf("line %d: duplicate %s key %q", keyNode.Line, fieldName, keyNode.Value)
			}
			if hasPipelineKey {
				return "", false, nil, false, fmt.Errorf("line %d: %s cannot set both pipeline and preset", keyNode.Line, fieldName)
			}
			if valNode.Kind != yaml.ScalarNode || valNode.Tag != "!!str" {
				return "", false, nil, false, fmt.Errorf("line %d: %s preset must be a string", valNode.Line, fieldName)
			}
			preset = valNode.Value
			hasPresetKey = true
			hasPreset = true
		case "vars":
			if hasVars {
				return "", false, nil, false, fmt.Errorf("line %d: duplicate %s key %q", keyNode.Line, fieldName, keyNode.Value)
			}
			if valNode.Kind == yaml.ScalarNode && valNode.Tag == "!!null" {
				hasVars = true
				vars = nil
				continue
			}
			if valNode.Kind != yaml.MappingNode {
				return "", false, nil, false, fmt.Errorf("line %d: %s vars must be a mapping of string values", valNode.Line, fieldName)
			}
			parsed := make(map[string]string, len(valNode.Content)/2)
			for j := 0; j < len(valNode.Content); j += 2 {
				varKey := valNode.Content[j]
				varVal := valNode.Content[j+1]
				if varKey.Kind != yaml.ScalarNode || varKey.Tag != "!!str" {
					return "", false, nil, false, fmt.Errorf("line %d: %s var name must be a string", varKey.Line, fieldName)
				}
				if _, dup := parsed[varKey.Value]; dup {
					return "", false, nil, false, fmt.Errorf("line %d: duplicate %s var %q", varKey.Line, fieldName, varKey.Value)
				}
				if varVal.Kind != yaml.ScalarNode || varVal.Tag != "!!str" {
					return "", false, nil, false, fmt.Errorf("line %d: %s var %q must be a string", varVal.Line, fieldName, varKey.Value)
				}
				parsed[varKey.Value] = varVal.Value
			}
			vars = parsed
			hasVars = true
		default:
			return "", false, nil, false, fmt.Errorf("unknown key %s.%s on line %d", fieldName, keyNode.Value, keyNode.Line)
		}
	}
	return preset, hasPreset, vars, hasVars, nil
}

func (t *rawTriggerYAML) UnmarshalYAML(value *yaml.Node) error {
	t.set = true
	switch value.Kind {
	case yaml.ScalarNode:
		if value.Tag != "!!str" {
			return fmt.Errorf("line %d: trigger must be a pipeline name or mapping", value.Line)
		}
		t.preset = value.Value
		t.hasPreset = true
		return nil
	case yaml.MappingNode:
		preset, hasPreset, vars, hasVars, err := unmarshalTriggerMapping(value, "trigger")
		if err != nil {
			return err
		}
		t.preset = preset
		t.hasPreset = hasPreset
		t.vars = vars
		t.hasVars = hasVars
		return nil
	default:
		return fmt.Errorf("line %d: trigger must be a pipeline name or mapping", value.Line)
	}
}

func parseOnMerge(value *yaml.Node) ([]TriggerSpec, bool, error) {
	if value == nil || value.Kind == 0 {
		return nil, false, nil
	}
	decodeItem := func(node *yaml.Node) (TriggerSpec, error) {
		if node.Kind != yaml.MappingNode {
			return TriggerSpec{}, fmt.Errorf("line %d: on_merge entry must be a mapping", node.Line)
		}
		preset, _, vars, _, err := unmarshalTriggerMapping(node, "on_merge")
		if err != nil {
			return TriggerSpec{}, err
		}
		preset = strings.TrimSpace(preset)
		if preset == "" {
			return TriggerSpec{}, fmt.Errorf("line %d: on_merge pipeline is required", node.Line)
		}
		var copiedVars map[string]string
		if len(vars) > 0 {
			copiedVars = maps.Clone(vars)
		}
		return TriggerSpec{Preset: preset, Vars: copiedVars}, nil
	}
	switch value.Kind {
	case yaml.ScalarNode:
		if value.Tag == "!!null" {
			return nil, true, nil
		}
		return nil, false, fmt.Errorf("line %d: on_merge must be a mapping or list of mappings", value.Line)
	case yaml.MappingNode:
		spec, err := decodeItem(value)
		if err != nil {
			return nil, false, err
		}
		return []TriggerSpec{spec}, true, nil
	case yaml.SequenceNode:
		if len(value.Content) == 0 {
			return nil, true, nil
		}
		specs := make([]TriggerSpec, 0, len(value.Content))
		for _, item := range value.Content {
			spec, err := decodeItem(item)
			if err != nil {
				return nil, false, err
			}
			specs = append(specs, spec)
		}
		return specs, true, nil
	default:
		return nil, false, fmt.Errorf("line %d: on_merge must be a mapping or list of mappings", value.Line)
	}
}

type rawStep struct {
	name              string
	before            string
	after             string
	run               string
	hasCommand        bool
	gate              *rawGate
	trigger           *rawTrigger
	timeoutMillis     int64
	idleTimeoutMillis int64
	harness           string
	model             string
}

// ValidateHarnessOverride checks that value is empty or a supported harness name.
func ValidateHarnessOverride(value string) error {
	if value == "" {
		return nil
	}
	if _, ok := harness.Find(value); !ok {
		return fmt.Errorf("harness must be one of %s, not %q", strings.Join(harness.Names(), ", "), value)
	}
	return nil
}

func validateHarnessOverride(value string) error { return ValidateHarnessOverride(value) }

type presetInputYAML struct {
	Description string  `yaml:"description"`
	Default     *string `yaml:"default"`
}

type presetStepYAML struct {
	Name        string         `yaml:"name"`
	Before      string         `yaml:"before"`
	After       string         `yaml:"after"`
	Run         string         `yaml:"run"`
	Agent       string         `yaml:"agent"`
	Gate        rawGateYAML    `yaml:"gate"`
	Trigger     rawTriggerYAML `yaml:"trigger"`
	Timeout     string         `yaml:"timeout"`
	IdleTimeout string         `yaml:"idle_timeout"`
	Harness     string         `yaml:"harness"`
	Model       string         `yaml:"model"`
}

type presetYAML struct {
	Description string                     `yaml:"description"`
	Extends     string                     `yaml:"extends"`
	Timeout     string                     `yaml:"timeout"`
	Harness     string                     `yaml:"harness"`
	Model       string                     `yaml:"model"`
	RunsOn      *[]string                  `yaml:"runs_on"`
	Inputs      map[string]presetInputYAML `yaml:"inputs"`
	OnMerge     yaml.Node                  `yaml:"on_merge"`
	Scorers     yaml.Node                  `yaml:"scorers"`
	Steps       []presetStepYAML           `yaml:"steps"`
}

func parsePreset(name, body string, agents map[string]harness.Agent) (rawPreset, error) {
	var settings presetYAML
	if err := config.DecodeStrict(name, []byte(body), &settings); err != nil {
		return rawPreset{}, err
	}
	return buildRawPreset(name, settings, agents, nil, false)
}

func buildRawPreset(name string, settings presetYAML, agents map[string]harness.Agent, availableScorers map[string]Scorer, consolidated bool) (rawPreset, error) {
	timeout, err := parseDuration("timeout", settings.Timeout)
	if err != nil {
		return rawPreset{}, err
	}
	if err := validateHarnessOverride(settings.Harness); err != nil {
		return rawPreset{}, err
	}
	var runsOn []string
	hasRunsOn := settings.RunsOn != nil
	if hasRunsOn {
		runsOn, err = config.NormalizeLabels(*settings.RunsOn)
		if err != nil {
			return rawPreset{}, fmt.Errorf("runs_on: %w", err)
		}
	}
	var inputs map[string]Input
	if len(settings.Inputs) > 0 {
		inputs = make(map[string]Input, len(settings.Inputs))
		for _, inputName := range slices.Sorted(maps.Keys(settings.Inputs)) {
			if inputName == ReservedInputRepo {
				return rawPreset{}, fmt.Errorf("input %q is reserved", inputName)
			}
			if !validInputName.MatchString(inputName) {
				return rawPreset{}, fmt.Errorf("input %q: invalid name (must match ^[a-z][a-z0-9_]*$)", inputName)
			}
			rawInput := settings.Inputs[inputName]
			in := Input{
				Description: strings.Join(strings.Fields(rawInput.Description), " "),
			}
			if rawInput.Default != nil {
				if err := ValidateInputValue(inputName, *rawInput.Default); err != nil {
					return rawPreset{}, fmt.Errorf("input %s default: %w", inputName, err)
				}
				val := *rawInput.Default
				in.Default = &val
			}
			inputs[inputName] = in
		}
	}
	onMerge, hasOnMerge, err := parseOnMerge(&settings.OnMerge)
	if err != nil {
		return rawPreset{}, err
	}
	var (
		scorers    []string
		hasScorers bool
	)
	if settings.Scorers.Kind != 0 {
		if !consolidated {
			return rawPreset{}, fmt.Errorf("line %d: scorers is only supported in %s", settings.Scorers.Line, FactoryFileName)
		}
		scorers, hasScorers, err = parseScorers(&settings.Scorers, availableScorers)
		if err != nil {
			return rawPreset{}, err
		}
	}
	preset := rawPreset{
		name:        name,
		extends:     settings.Extends,
		description: strings.Join(strings.Fields(settings.Description), " "),
		timeout:     timeout,
		harness:     settings.Harness,
		model:       strings.TrimSpace(settings.Model),
		runsOn:      runsOn,
		hasRunsOn:   hasRunsOn,
		inputs:      inputs,
		onMerge:     onMerge,
		hasOnMerge:  hasOnMerge,
		scorers:     scorers,
		hasScorers:  hasScorers,
	}
	if preset.extends == "" && len(settings.Steps) == 0 {
		return rawPreset{}, errors.New("a pipeline needs at least one step")
	}
	names := map[string]bool{}
	for index, step := range settings.Steps {
		if !validName.MatchString(step.Name) {
			return rawPreset{}, fmt.Errorf("step %d: invalid name %q", index+1, step.Name)
		}
		if names[step.Name] {
			return rawPreset{}, fmt.Errorf("step %s is listed twice", step.Name)
		}
		names[step.Name] = true
		if err := validateHarnessOverride(step.Harness); err != nil {
			return rawPreset{}, fmt.Errorf("step %s: %w", step.Name, err)
		}
		if step.Before != "" && step.After != "" {
			return rawPreset{}, fmt.Errorf("step %s: give it before or after, not both", step.Name)
		}
		if (step.Before != "" || step.After != "") && preset.extends == "" {
			return rawPreset{}, fmt.Errorf("step %s: before and after are only allowed in pipelines using extends", step.Name)
		}
		run := step.Run
		hasCommand := false
		var gate *rawGate
		var trigger *rawTrigger
		if step.Gate.set && step.Trigger.set {
			return rawPreset{}, fmt.Errorf("step %s: gate cannot be combined with trigger", step.Name)
		}
		if step.Gate.set {
			if step.Agent != "" || step.Run != "" {
				return rawPreset{}, fmt.Errorf("step %s: gate cannot be combined with agent or run", step.Name)
			}
			if step.Timeout != "" {
				return rawPreset{}, fmt.Errorf("step %s: put timeout inside gate:, not at step level", step.Name)
			}
			if step.IdleTimeout != "" {
				return rawPreset{}, fmt.Errorf("step %s: gate steps cannot set idle_timeout", step.Name)
			}
			if step.Harness != "" || strings.TrimSpace(step.Model) != "" {
				return rawPreset{}, fmt.Errorf("step %s: gate steps cannot set harness or model", step.Name)
			}
			gateTimeout, err := parseDuration("step "+step.Name+": gate.timeout", step.Gate.timeout)
			if err != nil {
				return rawPreset{}, err
			}
			gate = &rawGate{
				message:       step.Gate.message,
				hasMessage:    step.Gate.hasMessage,
				timeoutMillis: gateTimeout.Milliseconds(),
				hasTimeout:    step.Gate.hasTimeout,
				details:       step.Gate.details,
				hasDetails:    step.Gate.hasDetails,
			}
		} else if step.Trigger.set {
			if step.Agent != "" || step.Run != "" {
				return rawPreset{}, fmt.Errorf("step %s: trigger cannot be combined with agent, run, or gate", step.Name)
			}
			if step.Timeout != "" || step.IdleTimeout != "" {
				return rawPreset{}, fmt.Errorf("step %s: trigger steps cannot set timeout or idle_timeout", step.Name)
			}
			if step.Harness != "" || strings.TrimSpace(step.Model) != "" {
				return rawPreset{}, fmt.Errorf("step %s: trigger steps cannot set harness or model", step.Name)
			}
			trigger = &rawTrigger{
				preset:    strings.TrimSpace(step.Trigger.preset),
				hasPreset: step.Trigger.hasPreset,
				vars:      maps.Clone(step.Trigger.vars),
				hasVars:   step.Trigger.hasVars,
			}
		} else {
			switch {
			case step.Agent != "" && strings.TrimSpace(step.Run) != "":
				return rawPreset{}, fmt.Errorf("step %s: give it agent or run, not both", step.Name)
			case step.Agent != "":
				if _, ok := agents[step.Agent]; !ok {
					return rawPreset{}, fmt.Errorf("step %s: agent %q is not in agents/", step.Name, step.Agent)
				}
				run = "machinist agent " + step.Agent
				hasCommand = true
			case strings.TrimSpace(step.Run) != "":
				hasCommand = true
			case preset.extends == "" || step.Run != "":
				return rawPreset{}, fmt.Errorf("step %s: give it agent or run", step.Name)
			}
		}
		stepTimeout, err := parseDuration("step "+step.Name+": timeout", step.Timeout)
		if err != nil {
			return rawPreset{}, err
		}
		idleTimeout, err := parseDuration("step "+step.Name+": idle_timeout", step.IdleTimeout)
		if err != nil {
			return rawPreset{}, err
		}
		preset.steps = append(preset.steps, rawStep{
			name:              step.Name,
			before:            step.Before,
			after:             step.After,
			run:               run,
			hasCommand:        hasCommand,
			gate:              gate,
			trigger:           trigger,
			timeoutMillis:     stepTimeout.Milliseconds(),
			idleTimeoutMillis: idleTimeout.Milliseconds(),
			harness:           step.Harness,
			model:             strings.TrimSpace(step.Model),
		})
	}
	if preset.extends == "" && preset.description == "" {
		return rawPreset{}, errors.New("add a description: one sentence on what a job on this pipeline does")
	}
	return preset, nil
}

// resolvePresets expands extends chains and applies preset-level harness/model
// defaults to every step that does not set its own override.
func resolvePresets(raw map[string]rawPreset) (map[string]Preset, error) {
	resolvedRaw := map[string]rawPreset{}
	var resolve func(name string, chain []string) (rawPreset, error)
	resolve = func(name string, chain []string) (rawPreset, error) {
		if done, ok := resolvedRaw[name]; ok {
			return done, nil
		}
		if idx := slices.Index(chain, name); idx >= 0 {
			cycle := strings.Join(append(append([]string(nil), chain[idx:]...), name), " -> ")
			return rawPreset{}, fmt.Errorf("%s: extends cycle: %s", chain[idx], cycle)
		}
		current := raw[name]
		if current.extends == "" {
			resolvedRaw[name] = current
			return current, nil
		}
		if _, ok := raw[current.extends]; !ok {
			return rawPreset{}, fmt.Errorf("%s: extends unknown pipeline %q", name, current.extends)
		}
		base, err := resolve(current.extends, append(chain, name))
		if err != nil {
			return rawPreset{}, err
		}
		merged := rawPreset{
			name:        current.name,
			extends:     current.extends,
			description: base.description,
			timeout:     base.timeout,
			runsOn:      slices.Clone(base.runsOn),
			hasRunsOn:   base.hasRunsOn,
			inputs:      cloneInputs(base.inputs),
			onMerge:     cloneTriggerSpecs(base.onMerge),
			hasOnMerge:  base.hasOnMerge,
			scorers:     slices.Clone(base.scorers),
			hasScorers:  base.hasScorers,
			steps:       append([]rawStep(nil), base.steps...),
		}
		if current.description != "" {
			merged.description = current.description
		}
		if current.timeout > 0 {
			merged.timeout = current.timeout
		}
		if current.hasRunsOn {
			merged.runsOn = slices.Clone(current.runsOn)
			merged.hasRunsOn = true
		}
		if current.hasOnMerge {
			merged.onMerge = cloneTriggerSpecs(current.onMerge)
			merged.hasOnMerge = true
		}
		if current.hasScorers {
			merged.scorers = slices.Clone(current.scorers)
			merged.hasScorers = true
		}
		if len(current.inputs) > 0 {
			if merged.inputs == nil {
				merged.inputs = make(map[string]Input, len(current.inputs))
			}
			for inputName, override := range current.inputs {
				if existing, ok := merged.inputs[inputName]; ok {
					if override.Description != "" {
						existing.Description = override.Description
					}
					if override.Default != nil {
						val := *override.Default
						existing.Default = &val
					}
					merged.inputs[inputName] = existing
					continue
				}
				merged.inputs[inputName] = cloneInput(override)
			}
		}
		merged.harness, merged.model = harness.MergeOverride(base.harness, base.model, current.harness, current.model)
		// Switching the preset harness invalidates inherited model-only step
		// overrides so a model from the previous harness is not passed to the
		// new one.
		harnessChanged := current.harness != "" && current.harness != base.harness
		baseStepNames := make(map[string]bool, len(merged.steps))
		for i, step := range merged.steps {
			if harnessChanged && step.harness == "" && step.gate == nil && step.trigger == nil {
				merged.steps[i].model = ""
			}
			baseStepNames[step.name] = true
		}
		afterOffsets := make(map[string]int)
		findStep := func(target string) int {
			for i, step := range merged.steps {
				if step.name == target {
					return i
				}
			}
			return -1
		}
		for _, override := range current.steps {
			if idx := findStep(override.name); idx >= 0 {
				if override.before != "" || override.after != "" {
					return rawPreset{}, fmt.Errorf("%s: step %s: before and after cannot be used when overriding an existing step", name, override.name)
				}
				existing := merged.steps[idx]
				switch {
				case override.gate != nil:
					if existing.gate != nil {
						mergedGate := *existing.gate
						if override.gate.hasMessage {
							mergedGate.message = override.gate.message
							mergedGate.hasMessage = true
						}
						if override.gate.hasTimeout {
							mergedGate.timeoutMillis = override.gate.timeoutMillis
							mergedGate.hasTimeout = true
						}
						if override.gate.hasDetails {
							mergedGate.details = override.gate.details
							mergedGate.hasDetails = true
						}
						existing.gate = &mergedGate
					} else {
						copiedGate := *override.gate
						existing.gate = &copiedGate
						existing.trigger = nil
						existing.run = ""
						existing.hasCommand = false
						existing.timeoutMillis = 0
						existing.idleTimeoutMillis = 0
						existing.harness = ""
						existing.model = ""
					}
				case override.trigger != nil:
					if existing.trigger != nil {
						mergedTrigger := cloneRawTrigger(existing.trigger)
						if override.trigger.hasPreset {
							if override.trigger.preset != existing.trigger.preset {
								mergedTrigger.vars = maps.Clone(override.trigger.vars)
								mergedTrigger.hasVars = override.trigger.hasVars
							}
							mergedTrigger.preset = override.trigger.preset
							mergedTrigger.hasPreset = true
						}
						if override.trigger.hasVars && (!override.trigger.hasPreset || override.trigger.preset == existing.trigger.preset) {
							if override.trigger.vars == nil {
								mergedTrigger.vars = nil
							} else {
								if mergedTrigger.vars == nil {
									mergedTrigger.vars = make(map[string]string, len(override.trigger.vars))
								}
								maps.Copy(mergedTrigger.vars, override.trigger.vars)
							}
							mergedTrigger.hasVars = true
						}
						existing.trigger = mergedTrigger
					} else {
						existing.trigger = cloneRawTrigger(override.trigger)
						existing.gate = nil
						existing.run = ""
						existing.hasCommand = false
						existing.timeoutMillis = 0
						existing.idleTimeoutMillis = 0
						existing.harness = ""
						existing.model = ""
					}
				case override.hasCommand:
					existing.gate = nil
					existing.trigger = nil
					existing.run = override.run
					existing.hasCommand = true
					if override.timeoutMillis > 0 {
						existing.timeoutMillis = override.timeoutMillis
					}
					if override.idleTimeoutMillis > 0 {
						existing.idleTimeoutMillis = override.idleTimeoutMillis
					}
					existing.harness, existing.model = harness.MergeOverride(existing.harness, existing.model, override.harness, override.model)
				default:
					if existing.gate != nil {
						if override.timeoutMillis > 0 {
							return rawPreset{}, fmt.Errorf("%s: step %s: put timeout inside gate:, not at step level", name, override.name)
						}
						if override.idleTimeoutMillis > 0 {
							return rawPreset{}, fmt.Errorf("%s: step %s: gate steps cannot set idle_timeout", name, override.name)
						}
						if override.harness != "" || override.model != "" {
							return rawPreset{}, fmt.Errorf("%s: step %s: gate steps cannot set harness or model", name, override.name)
						}
					} else if existing.trigger != nil {
						if override.timeoutMillis > 0 || override.idleTimeoutMillis > 0 {
							return rawPreset{}, fmt.Errorf("%s: step %s: trigger steps cannot set timeout or idle_timeout", name, override.name)
						}
						if override.harness != "" || override.model != "" {
							return rawPreset{}, fmt.Errorf("%s: step %s: trigger steps cannot set harness or model", name, override.name)
						}
					} else {
						if override.timeoutMillis > 0 {
							existing.timeoutMillis = override.timeoutMillis
						}
						if override.idleTimeoutMillis > 0 {
							existing.idleTimeoutMillis = override.idleTimeoutMillis
						}
						existing.harness, existing.model = harness.MergeOverride(existing.harness, existing.model, override.harness, override.model)
					}
				}
				merged.steps[idx] = existing
				continue
			}
			if !override.hasCommand && override.gate == nil && override.trigger == nil {
				return rawPreset{}, fmt.Errorf("%s: step %s: not in base pipeline %q; give it agent, run, gate, or trigger to add a new step", name, override.name, current.extends)
			}
			inserted := override
			if inserted.gate != nil {
				copiedGate := *inserted.gate
				inserted.gate = &copiedGate
			}
			inserted.trigger = cloneRawTrigger(inserted.trigger)
			inserted.before, inserted.after = "", ""
			switch {
			case override.before != "":
				if !baseStepNames[override.before] {
					return rawPreset{}, fmt.Errorf("%s: step %s: before references unknown step %q in base pipeline %q", name, override.name, override.before, current.extends)
				}
				insertAt := findStep(override.before)
				merged.steps = slices.Insert(merged.steps, insertAt, inserted)
			case override.after != "":
				if !baseStepNames[override.after] {
					return rawPreset{}, fmt.Errorf("%s: step %s: after references unknown step %q in base pipeline %q", name, override.name, override.after, current.extends)
				}
				insertAt := findStep(override.after) + 1 + afterOffsets[override.after]
				merged.steps = slices.Insert(merged.steps, insertAt, inserted)
				afterOffsets[override.after]++
			default:
				merged.steps = append(merged.steps, inserted)
			}
		}
		resolvedRaw[name] = merged
		return merged, nil
	}

	names := make([]string, 0, len(raw))
	for name := range raw {
		names = append(names, name)
	}
	sort.Strings(names)
	presets := make(map[string]Preset, len(raw))
	for _, name := range names {
		done, err := resolve(name, nil)
		if err != nil {
			return nil, err
		}
		checkoutIdx := -1
		for i, step := range done.steps {
			if step.name == "checkout" {
				checkoutIdx = i
				break
			}
		}
		steps := make([]runner.Step, len(done.steps))
		for i, step := range done.steps {
			if step.gate != nil {
				msg := strings.TrimSpace(step.gate.message)
				if msg == "" {
					return nil, fmt.Errorf("%s: step %s: gate message is required", name, step.name)
				}
				if strings.ContainsRune(msg, '\x00') || !utf8.ValidString(msg) {
					return nil, fmt.Errorf("%s: step %s: gate message must be valid UTF-8 without NUL bytes", name, step.name)
				}
				if len(msg) > MaxGateMessageBytes {
					return nil, fmt.Errorf("%s: step %s: gate message must be at most %d bytes", name, step.name, MaxGateMessageBytes)
				}
				if step.gate.details != "" && !protocol.ValidControlFileName(step.gate.details) {
					return nil, fmt.Errorf("%s: step %s: invalid gate details filename %q (must match ^[A-Za-z0-9][A-Za-z0-9_.-]*$)", name, step.name, step.gate.details)
				}
				if i == 0 {
					return nil, fmt.Errorf("%s: step %s: gate cannot be the first step", name, step.name)
				}
				if i == len(done.steps)-1 {
					return nil, fmt.Errorf("%s: step %s: gate cannot be the last step", name, step.name)
				}
				if checkoutIdx >= 0 && i <= checkoutIdx {
					return nil, fmt.Errorf("%s: step %s: gate must appear after checkout", name, step.name)
				}
				steps[i] = runner.Step{
					Name: step.name,
					Gate: &runner.Gate{
						Message:       msg,
						TimeoutMillis: step.gate.timeoutMillis,
						Details:       step.gate.details,
					},
				}
				continue
			}
			if step.trigger != nil {
				targetPreset := strings.TrimSpace(step.trigger.preset)
				if targetPreset == "" {
					return nil, fmt.Errorf("%s: step %s: trigger pipeline is required", name, step.name)
				}
				var triggerVars map[string]string
				if len(step.trigger.vars) > 0 {
					triggerVars = maps.Clone(step.trigger.vars)
				}
				steps[i] = runner.Step{
					Name: step.name,
					Trigger: &runner.Trigger{
						Preset: targetPreset,
						Vars:   triggerVars,
					},
				}
				continue
			}
			effHarness, effModel := harness.MergeOverride(done.harness, done.model, step.harness, step.model)
			steps[i] = runner.Step{
				Name:              step.name,
				Run:               step.run,
				TimeoutMillis:     step.timeoutMillis,
				IdleTimeoutMillis: step.idleTimeoutMillis,
				Harness:           effHarness,
				Model:             effModel,
			}
		}
		presets[name] = Preset{
			Name:        done.name,
			Description: done.description,
			Extends:     done.extends,
			Timeout:     done.timeout,
			Harness:     done.harness,
			Model:       done.model,
			RunsOn:      slices.Clone(done.runsOn),
			Inputs:      cloneInputs(done.inputs),
			OnMerge:     cloneTriggerSpecs(done.onMerge),
			Scorers:     slices.Clone(done.scorers),
			Steps:       steps,
		}
	}
	if err := validateTriggers(presets, names); err != nil {
		return nil, err
	}
	return presets, nil
}

type triggerEdge struct {
	label     string
	varSource string
	target    string
	vars      map[string]string
}

func presetTriggerEdges(p Preset) []triggerEdge {
	var edges []triggerEdge
	for _, step := range p.Steps {
		if step.Trigger == nil {
			continue
		}
		edges = append(edges, triggerEdge{
			label:     "step " + step.Name + ": trigger",
			varSource: "trigger",
			target:    step.Trigger.Preset,
			vars:      step.Trigger.Vars,
		})
	}
	for idx, spec := range p.OnMerge {
		label := "on_merge"
		if len(p.OnMerge) > 1 {
			label = fmt.Sprintf("on_merge[%d]", idx)
		}
		edges = append(edges, triggerEdge{
			label:     label,
			varSource: "on_merge",
			target:    spec.Preset,
			vars:      spec.Vars,
		})
	}
	return edges
}

// validateTriggers checks every trigger step and on_merge entry after extends
// resolution: target presets exist, trigger vars match declared child inputs
// (without repo) and satisfy value limits, every required child input is
// provided via non-empty trigger vars or a same-named non-empty input on the
// parent preset (including across chained trigger/on_merge graphs), and the
// combined trigger + on_merge graph is acyclic. It also records inherited
// non-empty input constraints on each preset so ResolveVars rejects empty
// overrides up front.
func validateTriggers(presets map[string]Preset, names []string) error {
	for _, name := range names {
		preset := presets[name]
		for _, edge := range presetTriggerEdges(preset) {
			target, ok := presets[edge.target]
			if !ok {
				return fmt.Errorf("%s: %s references unknown pipeline %q", preset.Name, edge.label, edge.target)
			}
			for _, varName := range slices.Sorted(maps.Keys(edge.vars)) {
				if varName == ReservedInputRepo {
					return fmt.Errorf("%s: %s var %q is reserved", preset.Name, edge.label, varName)
				}
				if _, declared := target.Inputs[varName]; !declared {
					return fmt.Errorf("%s: %s var %q is not an input of pipeline %q", preset.Name, edge.label, varName, target.Name)
				}
				if err := ValidateInputValue(varName, edge.vars[varName]); err != nil {
					return fmt.Errorf("%s: %s %w", preset.Name, edge.label, err)
				}
			}
			for _, req := range target.RequiredInputs() {
				if val, provided := edge.vars[req]; provided {
					if val == "" {
						return fmt.Errorf("%s: %s pipeline %q requires non-empty input %q", preset.Name, edge.label, target.Name, req)
					}
					continue
				}
				parentIn, inherited := preset.Inputs[req]
				if !inherited {
					return fmt.Errorf("%s: %s pipeline %q requires input %q, which is not provided in %s.vars or declared on pipeline %q", preset.Name, edge.label, target.Name, req, edge.varSource, preset.Name)
				}
				if parentIn.Default != nil && *parentIn.Default == "" {
					return fmt.Errorf("%s: %s pipeline %q requires non-empty input %q, but pipeline %q declares input %q with an empty default", preset.Name, edge.label, target.Name, req, preset.Name, req)
				}
			}
		}
	}

	const (
		unvisited = 0
		visiting  = 1
		visited   = 2
	)
	state := make(map[string]int, len(presets))
	postOrder := make([]string, 0, len(names))
	var visit func(name string, path []string) error
	visit = func(name string, path []string) error {
		state[name] = visiting
		nextPath := slices.Concat(path, []string{name})
		for _, edge := range presetTriggerEdges(presets[name]) {
			switch state[edge.target] {
			case visiting:
				idx := slices.Index(nextPath, edge.target)
				cycle := strings.Join(append(append([]string(nil), nextPath[idx:]...), edge.target), " -> ")
				return fmt.Errorf("trigger cycle: %s", cycle)
			case unvisited:
				if err := visit(edge.target, nextPath); err != nil {
					return err
				}
			}
		}
		state[name] = visited
		postOrder = append(postOrder, name)
		return nil
	}
	for _, name := range names {
		if state[name] == unvisited {
			if err := visit(name, nil); err != nil {
				return err
			}
		}
	}

	// Propagate non-empty input constraints bottom-up along the acyclic trigger
	// graph so chained inheritance (A -> B -> C) rejects empty defaults or empty
	// vars overrides and marks optional parent inputs that cannot accept "".
	nonEmpty := make(map[string]map[string]string, len(presets))
	for _, name := range postOrder {
		preset := presets[name]
		required := make(map[string]string)
		for _, req := range preset.RequiredInputs() {
			required[req] = preset.Name
		}
		var inheritedNonEmpty map[string]string
		for _, edge := range presetTriggerEdges(preset) {
			target := presets[edge.target]
			targetNonEmpty := nonEmpty[edge.target]
			for _, req := range slices.Sorted(maps.Keys(targetNonEmpty)) {
				downstream := targetNonEmpty[req]
				if val, provided := edge.vars[req]; provided {
					if val == "" {
						if downstream == target.Name {
							return fmt.Errorf("%s: %s pipeline %q requires non-empty input %q", preset.Name, edge.label, target.Name, req)
						}
						return fmt.Errorf("%s: %s pipeline %q requires non-empty input %q (inherited by downstream pipeline %q)", preset.Name, edge.label, target.Name, req, downstream)
					}
					continue
				}
				parentIn, inherited := preset.Inputs[req]
				if !inherited {
					continue
				}
				if parentIn.Default != nil && *parentIn.Default == "" {
					if downstream == target.Name {
						return fmt.Errorf("%s: %s pipeline %q requires non-empty input %q, but pipeline %q declares input %q with an empty default", preset.Name, edge.label, target.Name, req, preset.Name, req)
					}
					return fmt.Errorf("%s: %s pipeline %q requires non-empty input %q (inherited by downstream pipeline %q), but pipeline %q declares input %q with an empty default", preset.Name, edge.label, target.Name, req, downstream, preset.Name, req)
				}
				if _, exists := required[req]; !exists {
					required[req] = downstream
				}
				if !parentIn.Required() {
					if inheritedNonEmpty == nil {
						inheritedNonEmpty = make(map[string]string)
					}
					if _, exists := inheritedNonEmpty[req]; !exists {
						inheritedNonEmpty[req] = downstream
					}
				}
			}
		}
		nonEmpty[name] = required
		preset.inheritedNonEmpty = inheritedNonEmpty
		preset.nonEmptyComputed = true
		presets[name] = preset
	}
	return nil
}

// Validate checks what depends on the control plane's own configuration.
func (f *Factory) Validate(defaultPipeline string, repositories []string) error {
	if err := f.validatePresetOverrides(); err != nil {
		return fmt.Errorf("pipeline: %w", err)
	}
	def, ok := f.Preset(defaultPipeline)
	if !ok {
		return fmt.Errorf("default_pipeline %q is not in the factory", defaultPipeline)
	}
	if required := def.RequiredInputs(); len(required) > 0 {
		return fmt.Errorf("default_pipeline %q declares required inputs (%s) and cannot be used as default_pipeline", defaultPipeline, strings.Join(required, ", "))
	}
	if _, err := def.ResolveVars(nil); err != nil {
		return fmt.Errorf("default_pipeline %q: %w", defaultPipeline, err)
	}
	if err := f.ValidateAutomations(); err != nil {
		return err
	}
	for _, automation := range f.Automations {
		if !slices.Contains(repositories, automation.Repo) {
			return fmt.Errorf("automation %s: repository %q is not in github.repositories", automation.Name, automation.Repo)
		}
	}
	return nil
}

// ValidateAutomations checks pipeline references and inputs without deployment settings.
func (f *Factory) ValidateAutomations() error {
	for _, automation := range f.Automations {
		preset, ok := f.Preset(automation.Preset)
		if !ok {
			return fmt.Errorf("automation %s: pipeline %q is not in the factory", automation.Name, automation.Preset)
		}
		if _, err := preset.ResolveVars(automation.Vars); err != nil {
			return fmt.Errorf("automation %s: %w", automation.Name, err)
		}
		if err := preset.ValidateOverride(automation.Harness, automation.Model); err != nil {
			return fmt.Errorf("automation %s: %w", automation.Name, err)
		}
	}
	return nil
}

func readFile(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() > maxFileBytes {
		return "", fmt.Errorf("%s must be a regular file under 1 MiB", path)
	}
	body, err := os.ReadFile(path)
	// A Windows editor or checkout can save CRLF, which sh and front matter reject.
	return strings.ReplaceAll(string(body), "\r\n", "\n"), err
}

// eachFile visits matching files in name order. A missing directory has none.
func eachFile(directory, pattern string, visit func(name, body string) error) error {
	paths, err := filepath.Glob(filepath.Join(directory, pattern))
	if err != nil {
		return err
	}
	sort.Strings(paths)
	for _, path := range paths {
		name := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
		if !validName.MatchString(name) {
			return fmt.Errorf("invalid file name %q", filepath.Base(path))
		}
		body, err := readFile(path)
		if err != nil {
			return err
		}
		if err := visit(name, body); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}

const frontMatterFence = "---\n"

func parseAutomation(name, body string) (Automation, error) {
	if strings.HasPrefix(body, "+++\n") {
		return Automation{}, errors.New("front matter is TOML between +++ lines, and Machinist now reads YAML between --- lines")
	}
	if !strings.HasPrefix(body, frontMatterFence) {
		return Automation{}, errors.New("must start with --- YAML front matter")
	}
	front, prompt, found := strings.Cut(strings.TrimPrefix(body, frontMatterFence), "\n"+frontMatterFence)
	if !found {
		return Automation{}, errors.New("front matter is not closed with ---")
	}
	var settings struct {
		Schedule   string            `yaml:"schedule"`
		Timezone   string            `yaml:"timezone"`
		Repo       string            `yaml:"repo"`
		BaseBranch string            `yaml:"base_branch"`
		Pipeline   *string           `yaml:"pipeline"`
		Preset     *string           `yaml:"preset"`
		Harness    string            `yaml:"harness"`
		Model      string            `yaml:"model"`
		RunsOn     []string          `yaml:"runs_on"`
		Vars       map[string]string `yaml:"vars"`
	}
	if err := config.DecodeStrict(name, []byte(front), &settings); err != nil {
		return Automation{}, err
	}
	if settings.Pipeline != nil && settings.Preset != nil {
		return Automation{}, errors.New("cannot set both pipeline and preset")
	}
	var pipeline string
	if settings.Pipeline != nil {
		pipeline = strings.TrimSpace(*settings.Pipeline)
	} else if settings.Preset != nil {
		pipeline = strings.TrimSpace(*settings.Preset)
	}
	if settings.Repo == "" || pipeline == "" {
		return Automation{}, errors.New("repo and pipeline are required")
	}
	if err := protocol.ValidateBaseBranch(settings.BaseBranch); err != nil {
		return Automation{}, err
	}
	if err := ValidateHarnessOverride(strings.TrimSpace(settings.Harness)); err != nil {
		return Automation{}, err
	}
	runsOn, err := config.NormalizeLabels(settings.RunsOn)
	if err != nil {
		return Automation{}, fmt.Errorf("runs_on: %w", err)
	}
	if strings.TrimSpace(prompt) == "" {
		return Automation{}, errors.New("prompt is empty")
	}
	var cron *triggers.Cron
	schedule := strings.TrimSpace(settings.Schedule)
	timezone := strings.TrimSpace(settings.Timezone)
	if schedule != "" {
		var err error
		cron, err = triggers.ParseCron(schedule, timezone)
		if err != nil {
			return Automation{}, err
		}
	} else if timezone != "" {
		return Automation{}, errors.New("timezone requires schedule")
	}
	var vars map[string]string
	if len(settings.Vars) > 0 {
		vars = maps.Clone(settings.Vars)
	}
	return Automation{
		Name:       name,
		Repo:       settings.Repo,
		BaseBranch: settings.BaseBranch,
		Preset:     pipeline,
		Harness:    strings.TrimSpace(settings.Harness),
		Model:      strings.TrimSpace(settings.Model),
		RunsOn:     runsOn,
		Vars:       vars,
		Prompt:     strings.TrimSpace(prompt),
		Cron:       cron,
	}, nil
}
