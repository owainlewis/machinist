package factory

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/harness"
	"go.yaml.in/yaml/v3"
)

const (
	// FactoryFileName is the consolidated factory file inside the factory directory.
	FactoryFileName = "factory.yaml"
	// FactorySchemaVersion is the supported schema_version for factory.yaml.
	FactorySchemaVersion = "1"
)

// Layout describes how pipelines are stored in a factory directory.
type Layout int

const (
	// LayoutNone means neither factory.yaml nor directory pipeline files exist.
	LayoutNone Layout = iota
	// LayoutDirectory means pipelines live in pipelines/ and/or presets/.
	LayoutDirectory
	// LayoutConsolidated means every pipeline lives in factory.yaml.
	LayoutConsolidated
)

// String returns the stable machine-readable name of a factory layout.
func (l Layout) String() string {
	switch l {
	case LayoutConsolidated:
		return "consolidated"
	case LayoutDirectory:
		return "directory"
	default:
		return ""
	}
}

// DetectLayout inspects directory and reports its pipeline layout. It rejects
// non-regular factory.yaml entries and mixed layouts that contain both
// factory.yaml and directory pipeline definitions. Empty pipelines/ or presets/
// directories are harmless.
func DetectLayout(directory string) (Layout, error) {
	layout, _, err := detectPipelineLayout(directory)
	return layout, err
}

func detectPipelineLayout(directory string) (Layout, []string, error) {
	factoryPath := filepath.Join(directory, FactoryFileName)
	hasFactoryFile := false
	info, err := os.Lstat(factoryPath)
	if err == nil {
		if !info.Mode().IsRegular() {
			return LayoutNone, nil, fmt.Errorf("%s already exists and is not a regular file; replace it with a regular %s file or remove it", FactoryFileName, FactoryFileName)
		}
		hasFactoryFile = true
	} else if !errors.Is(err, fs.ErrNotExist) {
		return LayoutNone, nil, fmt.Errorf("inspect %s: %w", FactoryFileName, err)
	}

	dirFiles, err := findDirectoryPipelineFiles(directory)
	if err != nil {
		return LayoutNone, nil, err
	}

	if hasFactoryFile && len(dirFiles) > 0 {
		return LayoutNone, nil, fmt.Errorf(
			"cannot mix %s with directory pipeline definitions (%s); move all pipelines into %s and remove the directory files, or remove %s",
			FactoryFileName,
			strings.Join(dirFiles, ", "),
			FactoryFileName,
			FactoryFileName,
		)
	}
	if hasFactoryFile {
		return LayoutConsolidated, nil, nil
	}
	if len(dirFiles) > 0 {
		return LayoutDirectory, dirFiles, nil
	}
	return LayoutNone, nil, nil
}

func findDirectoryPipelineFiles(directory string) ([]string, error) {
	var files []string
	for _, subdir := range []string{"pipelines", "presets"} {
		dirPath := filepath.Join(directory, subdir)
		entries, err := os.ReadDir(dirPath)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read %s directory: %w", subdir, err)
		}
		for _, entry := range entries {
			name := entry.Name()
			ext := filepath.Ext(name)
			if ext == ".yaml" || ext == ".toml" {
				files = append(files, subdir+"/"+name)
			}
		}
	}
	sort.Strings(files)
	return files, nil
}

type factoryMetadata struct {
	schemaVersion string
	name          string
	description   string
	agentDefaults harness.AgentDefaults
}

type agentDefaultsYAML struct {
	Harness string `yaml:"harness"`
	Model   string `yaml:"model"`
}

type factoryYAML struct {
	SchemaVersion string                `yaml:"schema_version"`
	Name          string                `yaml:"name"`
	Description   string                `yaml:"description"`
	AgentDefaults *agentDefaultsYAML    `yaml:"agent_defaults"`
	Pipelines     map[string]presetYAML `yaml:"pipelines"`
}

type parsedFactoryFile struct {
	meta    factoryMetadata
	decoded factoryYAML
}

const allowedFactoryTopLevelKeys = "schema_version, name, description, agent_defaults, pipelines"

func decodeFactoryFile(body string) (*parsedFactoryFile, error) {
	var doc yaml.Node
	decoder := yaml.NewDecoder(bytes.NewReader([]byte(body)))
	if err := decoder.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("%s: file is empty; set schema_version: %q and define at least one pipeline under \"pipelines\"", FactoryFileName, FactorySchemaVersion)
		}
		return nil, fmt.Errorf("parse %s: %w", FactoryFileName, err)
	}
	var extra any
	if !errors.Is(decoder.Decode(&extra), io.EOF) {
		return nil, fmt.Errorf("%s: only one YAML document is allowed; remove extra YAML documents", FactoryFileName)
	}

	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return nil, fmt.Errorf("%s: file is empty; set schema_version: %q and define at least one pipeline under \"pipelines\"", FactoryFileName, FactorySchemaVersion)
	}
	root := resolveYAMLNode(doc.Content[0])
	if root.Kind == yaml.ScalarNode && root.Tag == "!!null" {
		return nil, fmt.Errorf("%s: file is empty; set schema_version: %q and define at least one pipeline under \"pipelines\"", FactoryFileName, FactorySchemaVersion)
	}
	if root.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s: line %d: document root must be a YAML mapping; set schema_version: %q and \"pipelines\"", FactoryFileName, root.Line, FactorySchemaVersion)
	}

	if err := checkDuplicateYAMLKeys(FactoryFileName, root, ""); err != nil {
		return nil, err
	}

	var (
		meta             factoryMetadata
		hasSchemaVersion bool
		pipelinesNode    *yaml.Node
	)
	for i := 0; i < len(root.Content); i += 2 {
		keyNode := root.Content[i]
		valNode := resolveYAMLNode(root.Content[i+1])
		if keyNode.Kind != yaml.ScalarNode || keyNode.Tag != "!!str" {
			return nil, fmt.Errorf("%s: line %d: top-level key must be a string (allowed top-level keys: %s)", FactoryFileName, keyNode.Line, allowedFactoryTopLevelKeys)
		}
		switch keyNode.Value {
		case "schema_version":
			if valNode.Kind != yaml.ScalarNode || valNode.Tag != "!!str" {
				return nil, fmt.Errorf("%s: line %d: schema_version must be the string %q; set schema_version: %q", FactoryFileName, valNode.Line, FactorySchemaVersion, FactorySchemaVersion)
			}
			if valNode.Value != FactorySchemaVersion {
				return nil, fmt.Errorf("%s: line %d: unsupported schema_version %q; set schema_version: %q", FactoryFileName, valNode.Line, valNode.Value, FactorySchemaVersion)
			}
			meta.schemaVersion = valNode.Value
			hasSchemaVersion = true
		case "name":
			value, err := parseOptionalMetadataString("name", valNode)
			if err != nil {
				return nil, err
			}
			meta.name = value
		case "description":
			value, err := parseOptionalMetadataString("description", valNode)
			if err != nil {
				return nil, err
			}
			meta.description = value
		case "agent_defaults":
			defaults, err := parseAgentDefaults(valNode)
			if err != nil {
				return nil, err
			}
			meta.agentDefaults = defaults
		case "pipelines":
			pipelinesNode = valNode
		default:
			return nil, fmt.Errorf("%s: unknown key %s on line %d (allowed top-level keys: %s); remove or rename it", FactoryFileName, keyNode.Value, keyNode.Line, allowedFactoryTopLevelKeys)
		}
	}

	if !hasSchemaVersion {
		return nil, fmt.Errorf("%s: schema_version is required; set schema_version: %q", FactoryFileName, FactorySchemaVersion)
	}
	if pipelinesNode == nil {
		return nil, fmt.Errorf("%s: pipelines is required; add at least one pipeline under \"pipelines\"", FactoryFileName)
	}
	if pipelinesNode.Kind == yaml.ScalarNode && pipelinesNode.Tag == "!!null" {
		return nil, fmt.Errorf("%s: line %d: pipelines must define at least one pipeline; add a pipeline under \"pipelines\"", FactoryFileName, pipelinesNode.Line)
	}
	if pipelinesNode.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s: line %d: pipelines must be a mapping of pipeline names to definitions; define each pipeline as a key under \"pipelines\"", FactoryFileName, pipelinesNode.Line)
	}
	if len(pipelinesNode.Content) == 0 {
		return nil, fmt.Errorf("%s: line %d: pipelines must define at least one pipeline; add a pipeline under \"pipelines\"", FactoryFileName, pipelinesNode.Line)
	}

	for i := 0; i < len(pipelinesNode.Content); i += 2 {
		keyNode := pipelinesNode.Content[i]
		valNode := resolveYAMLNode(pipelinesNode.Content[i+1])
		if keyNode.Kind != yaml.ScalarNode || keyNode.Tag != "!!str" {
			return nil, fmt.Errorf("%s: line %d: pipeline name %q must be a string; quote or rename it to match ^[A-Za-z0-9][A-Za-z0-9_-]*$", FactoryFileName, keyNode.Line, keyNode.Value)
		}
		if !validName.MatchString(keyNode.Value) {
			return nil, fmt.Errorf("%s: line %d: invalid pipeline name %q (must match ^[A-Za-z0-9][A-Za-z0-9_-]*$); rename it using letters, digits, hyphens, and underscores", FactoryFileName, keyNode.Line, keyNode.Value)
		}
		if valNode.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("%s: line %d: pipelines.%s must be a mapping; define steps (or extends) under pipelines.%s", FactoryFileName, valNode.Line, keyNode.Value, keyNode.Value)
		}
	}

	var decoded factoryYAML
	if err := config.DecodeStrict(FactoryFileName, []byte(body), &decoded); err != nil {
		if strings.Contains(err.Error(), "unknown key ") {
			return nil, fmt.Errorf("%w; remove or rename the unknown key", err)
		}
		return nil, err
	}
	return &parsedFactoryFile{meta: meta, decoded: decoded}, nil
}

func buildConsolidatedPresets(pipelines map[string]presetYAML, agents map[string]harness.Agent, scorers map[string]Scorer, allowScorers bool) (map[string]rawPreset, error) {
	rawPresets := make(map[string]rawPreset, len(pipelines))
	for _, name := range slices.Sorted(maps.Keys(pipelines)) {
		preset, err := buildRawPreset(name, pipelines[name], agents, scorers, allowScorers, true)
		if err != nil {
			return nil, fmt.Errorf("%s: pipelines.%s: %w", FactoryFileName, name, err)
		}
		rawPresets[name] = preset
	}
	return rawPresets, nil
}

func parseAgentDefaults(node *yaml.Node) (harness.AgentDefaults, error) {
	if node.Kind == yaml.ScalarNode && node.Tag == "!!null" {
		return harness.AgentDefaults{}, nil
	}
	if node.Kind != yaml.MappingNode {
		return harness.AgentDefaults{}, fmt.Errorf("%s: line %d: agent_defaults must be a mapping with optional harness and model; set agent_defaults as a YAML mapping", FactoryFileName, node.Line)
	}
	var (
		defaults  harness.AgentDefaults
		modelLine int
	)
	for i := 0; i < len(node.Content); i += 2 {
		keyNode := node.Content[i]
		valNode := resolveYAMLNode(node.Content[i+1])
		if keyNode.Kind != yaml.ScalarNode || keyNode.Tag != "!!str" {
			return harness.AgentDefaults{}, fmt.Errorf("%s: line %d: agent_defaults key must be a string (allowed keys: harness, model)", FactoryFileName, keyNode.Line)
		}
		switch keyNode.Value {
		case "harness":
			if valNode.Kind == yaml.ScalarNode && valNode.Tag == "!!null" {
				defaults.Harness = ""
				continue
			}
			if valNode.Kind != yaml.ScalarNode || valNode.Tag != "!!str" {
				return harness.AgentDefaults{}, fmt.Errorf("%s: line %d: agent_defaults.harness must be a string; set harness to one of %s", FactoryFileName, valNode.Line, strings.Join(harness.Names(), ", "))
			}
			if err := validateHarnessOverride(valNode.Value); err != nil {
				return harness.AgentDefaults{}, fmt.Errorf("%s: line %d: agent_defaults.%w", FactoryFileName, valNode.Line, err)
			}
			defaults.Harness = valNode.Value
		case "model":
			if valNode.Kind == yaml.ScalarNode && valNode.Tag == "!!null" {
				defaults.Model = ""
				continue
			}
			if valNode.Kind != yaml.ScalarNode || valNode.Tag != "!!str" {
				return harness.AgentDefaults{}, fmt.Errorf("%s: line %d: agent_defaults.model must be a string; set model to a plain string value", FactoryFileName, valNode.Line)
			}
			if strings.ContainsAny(valNode.Value, "\x00\r\n") {
				return harness.AgentDefaults{}, fmt.Errorf("%s: line %d: agent_defaults.model must be a single-line string without NUL bytes", FactoryFileName, valNode.Line)
			}
			defaults.Model = strings.TrimSpace(valNode.Value)
			modelLine = valNode.Line
		default:
			return harness.AgentDefaults{}, fmt.Errorf("%s: unknown key agent_defaults.%s on line %d (allowed keys: harness, model); remove or rename it", FactoryFileName, keyNode.Value, keyNode.Line)
		}
	}
	if defaults.Model != "" && defaults.Harness == "" {
		return harness.AgentDefaults{}, fmt.Errorf("%s: line %d: agent_defaults.model requires agent_defaults.harness; set agent_defaults.harness or remove agent_defaults.model", FactoryFileName, modelLine)
	}
	return defaults, nil
}

func parseOptionalMetadataString(field string, node *yaml.Node) (string, error) {
	if node.Kind == yaml.ScalarNode && node.Tag == "!!null" {
		return "", nil
	}
	if node.Kind != yaml.ScalarNode || node.Tag != "!!str" {
		return "", fmt.Errorf("%s: line %d: %s must be a string; set %s to a plain string value", FactoryFileName, node.Line, field, field)
	}
	if strings.ContainsRune(node.Value, '\x00') {
		return "", fmt.Errorf("%s: line %d: %s must not contain NUL bytes; remove NUL characters", FactoryFileName, node.Line, field)
	}
	return strings.Join(strings.Fields(node.Value), " "), nil
}

func resolveYAMLNode(node *yaml.Node) *yaml.Node {
	seen := map[*yaml.Node]bool{}
	for node != nil && node.Kind == yaml.AliasNode && node.Alias != nil {
		if seen[node] {
			break
		}
		seen[node] = true
		node = node.Alias
	}
	return node
}

func checkDuplicateYAMLKeys(source string, node *yaml.Node, path string) error {
	if node == nil {
		return nil
	}
	switch node.Kind {
	case yaml.DocumentNode:
		for _, child := range node.Content {
			if err := checkDuplicateYAMLKeys(source, child, path); err != nil {
				return err
			}
		}
	case yaml.SequenceNode:
		for idx, child := range node.Content {
			childPath := fmt.Sprintf("%s[%d]", path, idx)
			if path == "" {
				childPath = fmt.Sprintf("[%d]", idx)
			}
			if err := checkDuplicateYAMLKeys(source, child, childPath); err != nil {
				return err
			}
		}
	case yaml.MappingNode:
		seen := make(map[string]int, len(node.Content)/2)
		for i := 0; i < len(node.Content); i += 2 {
			keyNode := node.Content[i]
			valNode := node.Content[i+1]
			childPath := path
			if keyNode.Kind == yaml.ScalarNode {
				key := keyNode.Value
				if path != "" {
					childPath = path + "." + key
				} else {
					childPath = key
				}
				if firstLine, dup := seen[key]; dup {
					if source == FactoryFileName && path == "pipelines" {
						return fmt.Errorf("%s: line %d: duplicate pipeline %q (first defined on line %d); keep only one definition under \"pipelines\"", source, keyNode.Line, key, firstLine)
					}
					return fmt.Errorf("%s: line %d: duplicate key %q (first defined on line %d); remove the duplicate key", source, keyNode.Line, childPath, firstLine)
				}
				seen[key] = keyNode.Line
			}
			if err := checkDuplicateYAMLKeys(source, valNode, childPath); err != nil {
				return err
			}
		}
	}
	return nil
}
