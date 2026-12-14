package factory

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// TestFactoryV1JSONSchemaParity verifies offline that docs/schemas/factory.v1.schema.json
// agrees with factory.Load and factory.Validate on shared valid and invalid
// consolidated factory.yaml fixtures, including opt-in scorers.
func TestFactoryV1JSONSchemaParity(t *testing.T) {
	schemaPath := filepath.Join("..", "..", "docs", "schemas", "factory.v1.schema.json")
	rawSchema, err := os.ReadFile(schemaPath)
	if err != nil {
		t.Fatalf("read %s: %v", schemaPath, err)
	}
	var rootSchema map[string]any
	if err := json.Unmarshal(rawSchema, &rootSchema); err != nil {
		t.Fatalf("parse %s: %v", schemaPath, err)
	}
	defs, _ := rootSchema["$defs"].(map[string]any)

	baseFiles := map[string]string{
		"agents/implement.md": "---\nharness: claude\n---\nImplement the request.\n",
		"scorers/quality.md":  designExampleScorer,
		"scorers/strict.md":   "---\nharness: claude\npassing_score: 1\nlabels:\n  - {value: miss, score: 0}\n  - {value: hit, score: 1}\n---\nCheck strictly.\n",
	}

	fixtures := []struct {
		name      string
		yaml      string
		wantValid bool
	}{
		{
			name: "minimal valid without scorers",
			yaml: `schema_version: "1"
pipelines:
  default:
    description: Basic work.
    steps:
      - name: implement
        agent: implement
`,
			wantValid: true,
		},
		{
			name: "valid with metadata and single scorer opt-in",
			yaml: `schema_version: "1"
name: team-factory
description: Team engineering factory.
pipelines:
  default:
    description: Basic work with scorer.
    scorers: [quality]
    steps:
      - name: implement
        agent: implement
  unscored:
    extends: default
    scorers: []
`,
			wantValid: true,
		},
		{
			name: "valid with inputs gate trigger and on_merge",
			yaml: `schema_version: "1"
pipelines:
  deploy:
    description: Deploy change.
    inputs:
      env:
        description: Target environment
        default: staging
    steps:
      - name: ship
        run: echo ship
  default:
    description: Build and deploy.
    scorers: [quality]
    on_merge:
      - pipeline: deploy
        vars:
          env: prod
    steps:
      - name: checkout
        run: echo checkout
      - name: approve
        gate:
          message: Ship?
          timeout: 1h
      - name: implement
        agent: implement
`,
			wantValid: true,
		},
		{
			name: "valid with dotted runs_on bare required input and trigger vars override",
			yaml: `schema_version: "1"
pipelines:
  deploy:
    description: Deploy change.
    inputs:
      env:
    steps:
      - name: ship
        run: echo ship
  default:
    description: Build and trigger deploy.
    runs_on: [macos.arm64]
    steps:
      - name: implement
        agent: implement
      - name: deploy
        trigger:
          pipeline: deploy
          vars:
            env: staging
  prod:
    extends: default
    runs_on:
    steps:
      - name: deploy
        trigger:
          vars:
            env: prod
`,
			wantValid: true,
		},
		{
			name: "invalid schema_version integer",
			yaml: `schema_version: 1
pipelines:
  default:
    description: Bad version.
    steps:
      - name: work
        run: echo ok
`,
			wantValid: false,
		},
		{
			name: "invalid unsupported schema_version",
			yaml: `schema_version: "2"
pipelines:
  default:
    description: Bad version.
    steps:
      - name: work
        run: echo ok
`,
			wantValid: false,
		},
		{
			name: "invalid empty pipelines",
			yaml: `schema_version: "1"
pipelines: {}
`,
			wantValid: false,
		},
		{
			name: "invalid unknown top-level key",
			yaml: `schema_version: "1"
extra: true
pipelines:
  default:
    description: Bad top-level key.
    steps:
      - name: work
        run: echo ok
`,
			wantValid: false,
		},
		{
			name: "invalid multiple scorers",
			yaml: `schema_version: "1"
pipelines:
  default:
    description: Too many scorers.
    scorers: [quality, strict]
    steps:
      - name: work
        run: echo ok
`,
			wantValid: false,
		},
		{
			name: "invalid scalar scorer",
			yaml: `schema_version: "1"
pipelines:
  default:
    description: Scalar scorer.
    scorers: quality
    steps:
      - name: work
        run: echo ok
`,
			wantValid: false,
		},
		{
			name: "invalid null scorers",
			yaml: `schema_version: "1"
pipelines:
  default:
    description: Null scorer.
    scorers:
    steps:
      - name: work
        run: echo ok
`,
			wantValid: false,
		},
		{
			name: "invalid non-string scorer item",
			yaml: `schema_version: "1"
pipelines:
  default:
    description: Numeric scorer.
    scorers: [123]
    steps:
      - name: work
        run: echo ok
`,
			wantValid: false,
		},
		{
			name: "invalid scorer item with .md suffix",
			yaml: `schema_version: "1"
pipelines:
  default:
    description: Suffix scorer.
    scorers: [quality.md]
    steps:
      - name: work
        run: echo ok
`,
			wantValid: false,
		},
		{
			name: "invalid scorer item with path prefix",
			yaml: `schema_version: "1"
pipelines:
  default:
    description: Path scorer.
    scorers: [scorers/quality]
    steps:
      - name: work
        run: echo ok
`,
			wantValid: false,
		},
		{
			name: "invalid unknown pipeline key",
			yaml: `schema_version: "1"
pipelines:
  default:
    description: Unknown key.
    bogus: 1
    steps:
      - name: work
        run: echo ok
`,
			wantValid: false,
		},
		{
			name: "invalid pipeline missing steps and extends",
			yaml: `schema_version: "1"
pipelines:
  default:
    description: No steps.
`,
			wantValid: false,
		},
		{
			name: "invalid reserved input repo",
			yaml: `schema_version: "1"
pipelines:
  default:
    description: Reserved input.
    inputs:
      repo:
        description: Not allowed
    steps:
      - name: work
        run: echo ok
`,
			wantValid: false,
		},
		{
			name: "valid with agent_defaults harness and model",
			yaml: `schema_version: "1"
agent_defaults:
  harness: codex
  model: gpt-5-codex
pipelines:
  default:
    description: Uses agent defaults.
    steps:
      - name: implement
        agent: implement
`,
			wantValid: true,
		},
		{
			name: "valid with null agent_defaults",
			yaml: `schema_version: "1"
agent_defaults:
pipelines:
  default:
    description: Null agent defaults.
    steps:
      - name: implement
        agent: implement
`,
			wantValid: true,
		},
		{
			name: "valid with empty agent_defaults mapping",
			yaml: `schema_version: "1"
agent_defaults: {}
pipelines:
  default:
    description: Empty agent defaults.
    steps:
      - name: implement
        agent: implement
`,
			wantValid: true,
		},
		{
			name: "invalid agent_defaults model without harness",
			yaml: `schema_version: "1"
agent_defaults:
  model: gpt-5-codex
pipelines:
  default:
    description: Model without harness.
    steps:
      - name: work
        run: echo ok
`,
			wantValid: false,
		},
		{
			name: "invalid agent_defaults unknown key",
			yaml: `schema_version: "1"
agent_defaults:
  harness: codex
  extra: true
pipelines:
  default:
    description: Extra agent_defaults key.
    steps:
      - name: work
        run: echo ok
`,
			wantValid: false,
		},
		{
			name: "invalid agent_defaults multiline model",
			yaml: `schema_version: "1"
agent_defaults:
  harness: codex
  model: |
    line1
    line2
pipelines:
  default:
    description: Multiline model.
    steps:
      - name: work
        run: echo ok
`,
			wantValid: false,
		},
		{
			name: "invalid unknown harness",
			yaml: `schema_version: "1"
pipelines:
  default:
    description: Unknown harness.
    harness: unknown
    steps:
      - name: work
        run: echo ok
`,
			wantValid: false,
		},
	}

	for _, tc := range fixtures {
		t.Run(tc.name, func(t *testing.T) {
			// 1. Validate with offline JSON Schema.
			var doc any
			if err := yaml.Unmarshal([]byte(tc.yaml), &doc); err != nil {
				t.Fatalf("yaml.Unmarshal: %v", err)
			}
			schemaErr := validateSchemaNode(doc, rootSchema, defs, "$")

			// 2. Validate with factory.Load + factory.Validate.
			files := map[string]string{FactoryFileName: tc.yaml}
			for k, v := range baseFiles {
				files[k] = v
			}
			loaded, loadErr := Load(writeFiles(t, files))
			if loadErr == nil {
				loadErr = loaded.Validate("default", nil)
			}

			if tc.wantValid {
				if schemaErr != nil {
					t.Errorf("schema rejected valid fixture: %v", schemaErr)
				}
				if loadErr != nil {
					t.Errorf("factory.Load/Validate rejected valid fixture: %v", loadErr)
				}
			} else {
				if schemaErr == nil {
					t.Errorf("schema accepted invalid fixture")
				}
				if loadErr == nil {
					t.Errorf("factory.Load/Validate accepted invalid fixture")
				}
			}
		})
	}
}

// validateSchemaNode evaluates the JSON Schema Draft 2020-12 subset used by
// docs/schemas/factory.v1.schema.json hermetically with zero external deps.
func validateSchemaNode(val any, schema map[string]any, defs map[string]any, path string) error {
	if ref, ok := schema["$ref"].(string); ok {
		name := strings.TrimPrefix(ref, "#/$defs/")
		target, exists := defs[name].(map[string]any)
		if !exists {
			return fmt.Errorf("%s: unresolved $ref %q", path, ref)
		}
		return validateSchemaNode(val, target, defs, path)
	}
	if wantConst, hasConst := schema["const"]; hasConst {
		if fmt.Sprintf("%T:%v", val, val) != fmt.Sprintf("%T:%v", wantConst, wantConst) {
			return fmt.Errorf("%s: got %#v, want const %#v", path, val, wantConst)
		}
	}
	if enumRaw, hasEnum := schema["enum"].([]any); hasEnum {
		matched := false
		for _, candidate := range enumRaw {
			if val == candidate {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("%s: value %#v not in enum %v", path, val, enumRaw)
		}
	}
	if typeSpec, hasType := schema["type"]; hasType {
		if !matchesSchemaType(val, typeSpec) {
			return fmt.Errorf("%s: value %#v does not match type %v", path, val, typeSpec)
		}
	}
	if pattern, hasPattern := schema["pattern"].(string); hasPattern {
		if s, ok := val.(string); ok {
			if !matchSchemaPattern(pattern, s) {
				return fmt.Errorf("%s: %q does not match pattern %q", path, s, pattern)
			}
		}
	}
	if minLen, hasMinLen := schema["minLength"].(float64); hasMinLen {
		if s, ok := val.(string); ok && len(s) < int(minLen) {
			return fmt.Errorf("%s: string length %d < minLength %d", path, len(s), int(minLen))
		}
	}
	if obj, ok := val.(map[string]any); ok {
		if minProps, has := schema["minProperties"].(float64); has && len(obj) < int(minProps) {
			return fmt.Errorf("%s: object has %d properties, want >= %d", path, len(obj), int(minProps))
		}
		if reqRaw, has := schema["required"].([]any); has {
			for _, r := range reqRaw {
				key := r.(string)
				if _, exists := obj[key]; !exists {
					return fmt.Errorf("%s: missing required property %q", path, key)
				}
			}
		}
		props, _ := schema["properties"].(map[string]any)
		patProps, _ := schema["patternProperties"].(map[string]any)
		addProps, hasAddProps := schema["additionalProperties"]
		for k, v := range obj {
			matched := false
			if propSchema, exists := props[k].(map[string]any); exists {
				matched = true
				if err := validateSchemaNode(v, propSchema, defs, path+"."+k); err != nil {
					return err
				}
			}
			for pat, rawPatSchema := range patProps {
				if matchSchemaPattern(pat, k) {
					matched = true
					if err := validateSchemaNode(v, rawPatSchema.(map[string]any), defs, path+"."+k); err != nil {
						return err
					}
				}
			}
			if !matched && hasAddProps {
				switch ap := addProps.(type) {
				case bool:
					if !ap {
						return fmt.Errorf("%s: unknown property %q", path, k)
					}
				case map[string]any:
					if err := validateSchemaNode(v, ap, defs, path+"."+k); err != nil {
						return err
					}
				}
			}
		}
	}
	if arr, ok := val.([]any); ok {
		if minItems, has := schema["minItems"].(float64); has && len(arr) < int(minItems) {
			return fmt.Errorf("%s: array has %d items, want >= %d", path, len(arr), int(minItems))
		}
		if maxItems, has := schema["maxItems"].(float64); has && len(arr) > int(maxItems) {
			return fmt.Errorf("%s: array has %d items, want <= %d", path, len(arr), int(maxItems))
		}
		if itemSchema, has := schema["items"].(map[string]any); has {
			for i, item := range arr {
				if err := validateSchemaNode(item, itemSchema, defs, fmt.Sprintf("%s[%d]", path, i)); err != nil {
					return err
				}
			}
		}
	}
	if oneOfRaw, has := schema["oneOf"].([]any); has {
		matches := 0
		for _, sub := range oneOfRaw {
			if validateSchemaNode(val, sub.(map[string]any), defs, path) == nil {
				matches++
			}
		}
		if matches != 1 {
			return fmt.Errorf("%s: matched %d oneOf branches, want 1", path, matches)
		}
	}
	if anyOfRaw, has := schema["anyOf"].([]any); has {
		matched := false
		for _, sub := range anyOfRaw {
			if validateSchemaNode(val, sub.(map[string]any), defs, path) == nil {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("%s: matched 0 anyOf branches", path)
		}
	}
	if notRaw, has := schema["not"].(map[string]any); has {
		if validateSchemaNode(val, notRaw, defs, path) == nil {
			return fmt.Errorf("%s: matched disallowed 'not' schema", path)
		}
	}
	return nil
}

func matchesSchemaType(val any, typeSpec any) bool {
	checkOne := func(t string) bool {
		switch t {
		case "null":
			return val == nil
		case "string":
			_, ok := val.(string)
			return ok
		case "object":
			_, ok := val.(map[string]any)
			return ok
		case "array":
			_, ok := val.([]any)
			return ok
		case "boolean":
			_, ok := val.(bool)
			return ok
		case "integer":
			switch val.(type) {
			case int, int64:
				return true
			}
			return false
		case "number":
			switch val.(type) {
			case int, int64, float64:
				return true
			}
			return false
		default:
			return false
		}
	}
	switch spec := typeSpec.(type) {
	case string:
		return checkOne(spec)
	case []any:
		for _, entry := range spec {
			if s, ok := entry.(string); ok && checkOne(s) {
				return true
			}
		}
	}
	return false
}

// matchSchemaPattern handles the standard ECMA-262 patterns in our schema,
// including the reserved-name negative lookahead ^(?!repo$)[a-z][a-z0-9_]*$
// (Go's regexp/RE2 does not support negative lookaheads).
func matchSchemaPattern(pattern, s string) bool {
	if pattern == "^(?!repo$)[a-z][a-z0-9_]*$" {
		return s != "repo" && regexp.MustCompile(`^[a-z][a-z0-9_]*$`).MatchString(s)
	}
	return regexp.MustCompile(pattern).MatchString(s)
}
