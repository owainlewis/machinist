package factory

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/harness"
)

const designExampleScorer = `---
name: Request fit
harness: codex
sampling_rate: 25
passing_score: 2
labels:
  - {value: missed, score: 0}
  - {value: partial, score: 1}
  - {value: met, score: 2}
---
Compare the original request with the completed diff.
Choose missed for a forbidden change or a wholly missed request,
met for full coverage with regression tests, otherwise partial.
Explain the choice in one sentence.
`

func TestParseScorerValidExamples(t *testing.T) {
	t.Run("design example", func(t *testing.T) {
		got, err := ParseScorer("quality", designExampleScorer)
		if err != nil {
			t.Fatalf("ParseScorer() error = %v", err)
		}
		sum := sha256.Sum256([]byte(designExampleScorer))
		want := Scorer{
			ID:           "quality",
			Name:         "Request fit",
			Harness:      "codex",
			Model:        "",
			SamplingRate: 25,
			PassingScore: 2,
			Labels: []ScorerLabel{
				{Value: "missed", Score: 0},
				{Value: "partial", Score: 1},
				{Value: "met", Score: 2},
			},
			Rubric: "Compare the original request with the completed diff.\nChoose missed for a forbidden change or a wholly missed request,\nmet for full coverage with regression tests, otherwise partial.\nExplain the choice in one sentence.",
			Raw:    designExampleScorer,
			Digest: hex.EncodeToString(sum[:]),
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("ParseScorer() = %#v\nwant %#v", got, want)
		}
		if err := got.Validate(); err != nil {
			t.Fatalf("Validate() error = %v", err)
		}
	})

	t.Run("defaults missing sampling_rate to 100 and missing name to stem", func(t *testing.T) {
		body := `---
harness: claude
model: claude-opus-4-6
passing_score: 1
labels:
  - {value: fail, score: 0}
  - {value: pass, score: 1}
---
Judge whether the change meets the request.
`
		got, err := ParseScorer("request-fit_2", body)
		if err != nil {
			t.Fatalf("ParseScorer() error = %v", err)
		}
		if got.ID != "request-fit_2" || got.Name != "request-fit_2" {
			t.Fatalf("ID/Name = (%q, %q), want stem default", got.ID, got.Name)
		}
		if got.Harness != "claude" || got.Model != "claude-opus-4-6" {
			t.Fatalf("Harness/Model = (%q, %q)", got.Harness, got.Model)
		}
		if got.SamplingRate != 100 {
			t.Fatalf("SamplingRate = %d, want 100", got.SamplingRate)
		}
	})

	t.Run("sampling_rate boundaries 0 and 100", func(t *testing.T) {
		for _, tc := range []struct {
			rate    int
			harness string
			body    string
		}{
			{
				rate:    0,
				harness: "pi",
				body:    "---\nharness: pi\nsampling_rate: 0\npassing_score: 1\nlabels:\n  - {value: no, score: 0}\n  - {value: yes, score: 1}\n---\nCheck it.\n",
			},
			{
				rate:    100,
				harness: "agy",
				body:    "---\nharness: agy\nsampling_rate: 100\npassing_score: 1\nlabels:\n  - {value: no, score: 0}\n  - {value: yes, score: 1}\n---\nCheck it.\n",
			},
		} {
			got, err := ParseScorer("rate-check", tc.body)
			if err != nil {
				t.Fatalf("rate=%d ParseScorer() error = %v", tc.rate, err)
			}
			if got.SamplingRate != tc.rate || got.Harness != tc.harness {
				t.Fatalf("rate=%d got (%d, %q)", tc.rate, got.SamplingRate, got.Harness)
			}
		}
	})

	t.Run("negative scores, shared integer scores, strict above threshold, CRLF, and markdown horizontal rule", func(t *testing.T) {
		body := "---\r\nname:   Strict   check  \r\nharness: codex\r\npassing_score: 0\r\nlabels:\r\n  - {value: forbidden, score: -1}\r\n  - {value: missed, score: -1}\r\n  - {value: met, score: 2}\r\n---\r\nRule 1\r\n\r\n---\r\n\r\nRule 2\r\n"
		got, err := ParseScorer("strict", body)
		if err != nil {
			t.Fatalf("ParseScorer() error = %v", err)
		}
		if got.Name != "Strict check" {
			t.Fatalf("Name = %q, want collapsed whitespace", got.Name)
		}
		if got.PassingScore != 0 || len(got.Labels) != 3 {
			t.Fatalf("PassingScore=%d Labels=%+v", got.PassingScore, got.Labels)
		}
		if !strings.Contains(got.Rubric, "\n---\n") {
			t.Fatalf("Rubric lost horizontal rule: %q", got.Rubric)
		}
		if got.Raw != body {
			t.Fatalf("Raw was mutated; want exact original bytes")
		}
	})
}

func TestParseScorerInvalidExamples(t *testing.T) {
	cases := []struct {
		name string
		id   string
		body string
		want string
	}{
		{
			name: "invalid scorer id with extension",
			id:   "quality.md",
			body: designExampleScorer,
			want: "invalid scorer name",
		},
		{
			name: "invalid scorer id path traversal",
			id:   "../quality",
			body: designExampleScorer,
			want: "invalid scorer name",
		},
		{
			name: "empty scorer id",
			id:   "",
			body: designExampleScorer,
			want: "invalid scorer name",
		},
		{
			name: "oversized scorer file",
			id:   "huge",
			body: designExampleScorer + strings.Repeat("a", MaxScorerFileBytes),
			want: "exceeds",
		},
		{
			name: "invalid UTF-8",
			id:   "badutf8",
			body: designExampleScorer + string([]byte{0xff, 0xfe}),
			want: "valid UTF-8",
		},
		{
			name: "NUL byte in rubric",
			id:   "nul",
			body: designExampleScorer + "\x00",
			want: "NUL",
		},
		{
			name: "bare carriage return",
			id:   "cr",
			body: "---\nharness: codex\npassing_score: 1\nlabels:\n  - {value: a, score: 0}\n  - {value: b, score: 1}\n---\nline1\rline2\n",
			want: "bare carriage returns",
		},
		{
			name: "missing front matter",
			id:   "no-fm",
			body: "Just a rubric without front matter.\n",
			want: "must start with ---",
		},
		{
			name: "TOML front matter",
			id:   "toml",
			body: "+++\nharness = \"codex\"\n+++\nRubric.\n",
			want: "TOML",
		},
		{
			name: "unclosed front matter",
			id:   "unclosed",
			body: "---\nharness: codex\npassing_score: 1\n",
			want: "not closed",
		},
		{
			name: "empty front matter",
			id:   "empty-fm",
			body: "---\n---\nRubric.\n",
			want: "front matter is empty",
		},
		{
			name: "comment-only front matter",
			id:   "comment-fm",
			body: "---\n# comment\n---\nRubric.\n",
			want: "front matter is empty",
		},
		{
			name: "non-mapping front matter",
			id:   "seq-fm",
			body: "---\n- one\n- two\n---\nRubric.\n",
			want: "YAML mapping",
		},
		{
			name: "multi-document front matter",
			id:   "multidoc",
			body: "---\nharness: codex\npassing_score: 1\nlabels:\n  - {value: no, score: 0}\n  - {value: yes, score: 1}\n...\nextra: 1\n---\nRubric.\n",
			want: "single YAML document",
		},
		{
			name: "YAML merge key rejected",
			id:   "yaml-merge",
			body: "---\ndefaults: &d\n  harness: codex\n<<: *d\npassing_score: 1\nlabels:\n  - {value: no, score: 0}\n  - {value: yes, score: 1}\n---\nRubric.\n",
			want: "unknown key defaults",
		},
		{
			name: "YAML merge key directly rejected",
			id:   "yaml-merge-direct",
			body: "---\n<<: {harness: codex}\npassing_score: 1\nlabels:\n  - {value: no, score: 0}\n  - {value: yes, score: 1}\n---\nRubric.\n",
			want: "key must be a string",
		},
		{
			name: "integer overflow in passing_score",
			id:   "int-overflow",
			body: "---\nharness: codex\npassing_score: 9223372036854775808\nlabels:\n  - {value: no, score: 0}\n  - {value: yes, score: 1}\n---\nRubric.\n",
			want: "passing_score must be a valid integer",
		},
		{
			name: "duplicate front matter key",
			id:   "dup-key",
			body: "---\nharness: codex\nharness: claude\npassing_score: 1\nlabels:\n  - {value: no, score: 0}\n  - {value: yes, score: 1}\n---\nRubric.\n",
			want: `duplicate key "harness"`,
		},
		{
			name: "duplicate key inside label mapping",
			id:   "dup-label-key",
			body: "---\nharness: codex\npassing_score: 1\nlabels:\n  - {value: no, value: bad, score: 0}\n  - {value: yes, score: 1}\n---\nRubric.\n",
			want: `duplicate key "labels[0].value"`,
		},
		{
			name: "unknown front matter key command",
			id:   "unknown-command",
			body: "---\nharness: codex\ncommand: /bin/true\npassing_score: 1\nlabels:\n  - {value: no, score: 0}\n  - {value: yes, score: 1}\n---\nRubric.\n",
			want: "unknown key command",
		},
		{
			name: "unknown front matter key timeout",
			id:   "unknown-timeout",
			body: "---\nharness: codex\ntimeout: 5m\npassing_score: 1\nlabels:\n  - {value: no, score: 0}\n  - {value: yes, score: 1}\n---\nRubric.\n",
			want: "unknown key timeout",
		},
		{
			name: "missing harness",
			id:   "no-harness",
			body: "---\npassing_score: 1\nlabels:\n  - {value: no, score: 0}\n  - {value: yes, score: 1}\n---\nRubric.\n",
			want: "harness is required",
		},
		{
			name: "empty harness",
			id:   "empty-harness",
			body: "---\nharness: \"\"\npassing_score: 1\nlabels:\n  - {value: no, score: 0}\n  - {value: yes, score: 1}\n---\nRubric.\n",
			want: "harness must be one of",
		},
		{
			name: "unknown harness",
			id:   "unknown-harness",
			body: "---\nharness: llama\npassing_score: 1\nlabels:\n  - {value: no, score: 0}\n  - {value: yes, score: 1}\n---\nRubric.\n",
			want: "harness must be one of",
		},
		{
			name: "non-string harness",
			id:   "int-harness",
			body: "---\nharness: 123\npassing_score: 1\nlabels:\n  - {value: no, score: 0}\n  - {value: yes, score: 1}\n---\nRubric.\n",
			want: "harness must be a string",
		},
		{
			name: "blank explicit model",
			id:   "blank-model",
			body: "---\nharness: codex\nmodel: \"\"\npassing_score: 1\nlabels:\n  - {value: no, score: 0}\n  - {value: yes, score: 1}\n---\nRubric.\n",
			want: "model must not be empty",
		},
		{
			name: "non-string model",
			id:   "int-model",
			body: "---\nharness: codex\nmodel: 5\npassing_score: 1\nlabels:\n  - {value: no, score: 0}\n  - {value: yes, score: 1}\n---\nRubric.\n",
			want: "model must be a string",
		},
		{
			name: "whitespace-padded model",
			id:   "padded-model",
			body: "---\nharness: codex\nmodel: \" gpt-5 \"\npassing_score: 1\nlabels:\n  - {value: no, score: 0}\n  - {value: yes, score: 1}\n---\nRubric.\n",
			want: "leading or trailing whitespace",
		},
		{
			name: "blank explicit name",
			id:   "blank-name",
			body: "---\nname: \"   \"\nharness: codex\npassing_score: 1\nlabels:\n  - {value: no, score: 0}\n  - {value: yes, score: 1}\n---\nRubric.\n",
			want: "name must not be empty",
		},
		{
			name: "non-string name",
			id:   "int-name",
			body: "---\nname: 42\nharness: codex\npassing_score: 1\nlabels:\n  - {value: no, score: 0}\n  - {value: yes, score: 1}\n---\nRubric.\n",
			want: "name must be a string",
		},
		{
			name: "negative sampling_rate",
			id:   "neg-rate",
			body: "---\nharness: codex\nsampling_rate: -1\npassing_score: 1\nlabels:\n  - {value: no, score: 0}\n  - {value: yes, score: 1}\n---\nRubric.\n",
			want: "between 0 and 100",
		},
		{
			name: "sampling_rate above 100",
			id:   "high-rate",
			body: "---\nharness: codex\nsampling_rate: 101\npassing_score: 1\nlabels:\n  - {value: no, score: 0}\n  - {value: yes, score: 1}\n---\nRubric.\n",
			want: "between 0 and 100",
		},
		{
			name: "float sampling_rate",
			id:   "float-rate",
			body: "---\nharness: codex\nsampling_rate: 50.5\npassing_score: 1\nlabels:\n  - {value: no, score: 0}\n  - {value: yes, score: 1}\n---\nRubric.\n",
			want: "sampling_rate must be an integer",
		},
		{
			name: "string sampling_rate",
			id:   "str-rate",
			body: "---\nharness: codex\nsampling_rate: \"50\"\npassing_score: 1\nlabels:\n  - {value: no, score: 0}\n  - {value: yes, score: 1}\n---\nRubric.\n",
			want: "sampling_rate must be an integer",
		},
		{
			name: "null sampling_rate",
			id:   "null-rate",
			body: "---\nharness: codex\nsampling_rate:\npassing_score: 1\nlabels:\n  - {value: no, score: 0}\n  - {value: yes, score: 1}\n---\nRubric.\n",
			want: "sampling_rate must be an integer",
		},
		{
			name: "missing passing_score",
			id:   "no-pass",
			body: "---\nharness: codex\nlabels:\n  - {value: no, score: 0}\n  - {value: yes, score: 1}\n---\nRubric.\n",
			want: "passing_score is required",
		},
		{
			name: "float passing_score",
			id:   "float-pass",
			body: "---\nharness: codex\npassing_score: 1.0\nlabels:\n  - {value: no, score: 0}\n  - {value: yes, score: 2}\n---\nRubric.\n",
			want: "passing_score must be an integer",
		},
		{
			name: "string passing_score",
			id:   "str-pass",
			body: "---\nharness: codex\npassing_score: \"1\"\nlabels:\n  - {value: no, score: 0}\n  - {value: yes, score: 2}\n---\nRubric.\n",
			want: "passing_score must be an integer",
		},
		{
			name: "missing labels",
			id:   "no-labels",
			body: "---\nharness: codex\npassing_score: 1\n---\nRubric.\n",
			want: "labels is required",
		},
		{
			name: "empty labels list",
			id:   "empty-labels",
			body: "---\nharness: codex\npassing_score: 1\nlabels: []\n---\nRubric.\n",
			want: "at least two entries",
		},
		{
			name: "non-list labels",
			id:   "map-labels",
			body: "---\nharness: codex\npassing_score: 1\nlabels:\n  met: 1\n---\nRubric.\n",
			want: "labels must be a list",
		},
		{
			name: "non-mapping label entry",
			id:   "scalar-label",
			body: "---\nharness: codex\npassing_score: 1\nlabels:\n  - missed\n  - met\n---\nRubric.\n",
			want: "labels[0] must be a mapping",
		},
		{
			name: "missing label value",
			id:   "no-label-val",
			body: "---\nharness: codex\npassing_score: 1\nlabels:\n  - {score: 0}\n  - {value: met, score: 1}\n---\nRubric.\n",
			want: "labels[0].value is required",
		},
		{
			name: "missing label score",
			id:   "no-label-score",
			body: "---\nharness: codex\npassing_score: 1\nlabels:\n  - {value: missed}\n  - {value: met, score: 1}\n---\nRubric.\n",
			want: "labels[0].score is required",
		},
		{
			name: "float label score",
			id:   "float-label-score",
			body: "---\nharness: codex\npassing_score: 1\nlabels:\n  - {value: missed, score: 0}\n  - {value: met, score: 1.5}\n---\nRubric.\n",
			want: "labels[1].score must be an integer",
		},
		{
			name: "string label score",
			id:   "str-label-score",
			body: "---\nharness: codex\npassing_score: 1\nlabels:\n  - {value: missed, score: \"0\"}\n  - {value: met, score: 1}\n---\nRubric.\n",
			want: "labels[0].score must be an integer",
		},
		{
			name: "boolean label value",
			id:   "bool-label-val",
			body: "---\nharness: codex\npassing_score: 1\nlabels:\n  - {value: false, score: 0}\n  - {value: true, score: 1}\n---\nRubric.\n",
			want: "labels[0].value must be a string",
		},
		{
			name: "padded label value",
			id:   "padded-label",
			body: "---\nharness: codex\npassing_score: 1\nlabels:\n  - {value: \" missed \", score: 0}\n  - {value: met, score: 1}\n---\nRubric.\n",
			want: "leading or trailing whitespace",
		},
		{
			name: "extra field on label",
			id:   "extra-label-key",
			body: "---\nharness: codex\npassing_score: 1\nlabels:\n  - {value: missed, score: 0, description: bad}\n  - {value: met, score: 1}\n---\nRubric.\n",
			want: "unknown key labels[0].description",
		},
		{
			name: "duplicate label values",
			id:   "dup-labels",
			body: "---\nharness: codex\npassing_score: 1\nlabels:\n  - {value: met, score: 0}\n  - {value: met, score: 2}\n---\nRubric.\n",
			want: `duplicate label value "met"`,
		},
		{
			name: "all labels at or above threshold",
			id:   "none-below",
			body: "---\nharness: codex\npassing_score: 1\nlabels:\n  - {value: partial, score: 1}\n  - {value: met, score: 2}\n---\nRubric.\n",
			want: "below passing_score",
		},
		{
			name: "all labels below threshold",
			id:   "none-passing",
			body: "---\nharness: codex\npassing_score: 3\nlabels:\n  - {value: missed, score: 0}\n  - {value: partial, score: 2}\n---\nRubric.\n",
			want: "at or above passing_score",
		},
		{
			name: "single label only",
			id:   "single-label",
			body: "---\nharness: codex\npassing_score: 1\nlabels:\n  - {value: met, score: 1}\n---\nRubric.\n",
			want: "below passing_score",
		},
		{
			name: "empty rubric body after closing fence",
			id:   "empty-body",
			body: "---\nharness: codex\npassing_score: 1\nlabels:\n  - {value: no, score: 0}\n  - {value: yes, score: 1}\n---\n   \n\t\n",
			want: "rubric body after front matter is empty",
		},
		{
			name: "closing fence at EOF with no body",
			id:   "eof-fence",
			body: "---\nharness: codex\npassing_score: 1\nlabels:\n  - {value: no, score: 0}\n  - {value: yes, score: 1}\n---",
			want: "rubric body after front matter is empty",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseScorer(tc.id, tc.body); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ParseScorer(%q) error = %v, want substring %q", tc.id, err, tc.want)
			}
		})
	}
}

func TestParseScorerResultValidAndInvalid(t *testing.T) {
	rubric, err := ParseScorer("quality", designExampleScorer)
	if err != nil {
		t.Fatalf("ParseScorer() error = %v", err)
	}

	t.Run("valid failing label derives score and threshold false", func(t *testing.T) {
		raw := []byte(`{"label":"partial","reason":"The API accepts the name but the browser still disables Add."}`)
		got, err := rubric.ParseResult(raw)
		if err != nil {
			t.Fatalf("ParseResult() error = %v", err)
		}
		want := ScorerResult{
			Label:        "partial",
			Score:        1,
			PassingScore: 2,
			Passed:       false,
			Reason:       "The API accepts the name but the browser still disables Add.",
		}
		if got != want {
			t.Fatalf("ParseResult() = %+v, want %+v", got, want)
		}
	})

	t.Run("valid passing label at threshold with pretty JSON and angle brackets", func(t *testing.T) {
		raw := []byte("{\n  \"label\": \"met\",\n  \"reason\": \"  Escapes <entry> tags and passes when x < 1.  \"\n}\n")
		got, err := ParseScorerResult(raw, rubric)
		if err != nil {
			t.Fatalf("ParseScorerResult() error = %v", err)
		}
		if got.Label != "met" || got.Score != 2 || got.PassingScore != 2 || !got.Passed {
			t.Fatalf("got = %+v", got)
		}
		if got.Reason != "Escapes <entry> tags and passes when x < 1." {
			t.Fatalf("Reason = %q", got.Reason)
		}
	})

	t.Run("exact MaxScorerReasonBytes boundary succeeds", func(t *testing.T) {
		reason := strings.Repeat("a", MaxScorerReasonBytes)
		got, err := rubric.ParseResult([]byte(`{"label":"missed","reason":"` + reason + `"}`))
		if err != nil {
			t.Fatalf("ParseResult() error = %v", err)
		}
		if got.Score != 0 || got.Passed || len(got.Reason) != MaxScorerReasonBytes {
			t.Fatalf("got = %+v", got)
		}
	})

	invalidCases := []struct {
		name string
		raw  []byte
		want string
	}{
		{
			name: "empty reply",
			raw:  nil,
			want: "empty",
		},
		{
			name: "whitespace-only reply",
			raw:  []byte("   \n\t "),
			want: "empty",
		},
		{
			name: "oversized raw reply",
			raw:  []byte(`{"label":"met","reason":"ok"}` + strings.Repeat(" ", MaxScorerReplyBytes)),
			want: "reply exceeds",
		},
		{
			name: "invalid UTF-8 bytes",
			raw:  []byte("{\"label\":\"met\",\"reason\":\"bad\xfftext\"}"),
			want: "valid UTF-8",
		},
		{
			name: "unknown label",
			raw:  []byte(`{"label":"excellent","reason":"Great job."}`),
			want: `label "excellent" is not declared`,
		},
		{
			name: "case-mismatched label",
			raw:  []byte(`{"label":"MET","reason":"Great job."}`),
			want: `label "MET" is not declared`,
		},
		{
			name: "whitespace-padded label",
			raw:  []byte(`{"label":" met ","reason":"Great job."}`),
			want: `label " met " is not declared`,
		},
		{
			name: "missing label",
			raw:  []byte(`{"reason":"Great job."}`),
			want: `missing required field "label"`,
		},
		{
			name: "missing reason",
			raw:  []byte(`{"label":"met"}`),
			want: `missing required field "reason"`,
		},
		{
			name: "empty object",
			raw:  []byte(`{}`),
			want: `missing required field "label"`,
		},
		{
			name: "extra field score",
			raw:  []byte(`{"label":"met","reason":"Good.","score":2}`),
			want: `unknown field "score"`,
		},
		{
			name: "extra field abstain",
			raw:  []byte(`{"label":"met","reason":"Good.","abstain":false}`),
			want: `unknown field "abstain"`,
		},
		{
			name: "legacy numeric score response rejected",
			raw:  []byte(`{"score":1,"reason":"Partial."}`),
			want: `unknown field "score"`,
		},
		{
			name: "case-mismatched key Label",
			raw:  []byte(`{"Label":"met","reason":"Good."}`),
			want: `unknown field "Label"`,
		},
		{
			name: "duplicate label key",
			raw:  []byte(`{"label":"missed","label":"met","reason":"Good."}`),
			want: `duplicate field "label"`,
		},
		{
			name: "duplicate label key via unicode escape",
			raw:  []byte(`{"label":"missed","\u006cabel":"met","reason":"Good."}`),
			want: `duplicate field "label"`,
		},
		{
			name: "duplicate reason key",
			raw:  []byte(`{"label":"met","reason":"First.","reason":"Second."}`),
			want: `duplicate field "reason"`,
		},
		{
			name: "non-string label integer",
			raw:  []byte(`{"label":2,"reason":"Good."}`),
			want: `"label" must be a string`,
		},
		{
			name: "non-string label null",
			raw:  []byte(`{"label":null,"reason":"Good."}`),
			want: `"label" must be a string`,
		},
		{
			name: "non-string label object",
			raw:  []byte(`{"label":{},"reason":"Good."}`),
			want: `"label" must be a string`,
		},
		{
			name: "non-string reason null",
			raw:  []byte(`{"label":"met","reason":null}`),
			want: `"reason" must be a string`,
		},
		{
			name: "non-string reason array",
			raw:  []byte(`{"label":"met","reason":["Good."]}`),
			want: `"reason" must be a string`,
		},
		{
			name: "empty reason",
			raw:  []byte(`{"label":"met","reason":""}`),
			want: "reason must not be empty",
		},
		{
			name: "whitespace-only reason",
			raw:  []byte(`{"label":"met","reason":"   "}`),
			want: "reason must not be empty",
		},
		{
			name: "oversized reason",
			raw:  []byte(`{"label":"met","reason":"` + strings.Repeat("a", MaxScorerReasonBytes+1) + `"}`),
			want: "reason exceeds",
		},
		{
			name: "oversized multi-byte UTF-8 reason",
			raw:  []byte(`{"label":"met","reason":"` + strings.Repeat("é", MaxScorerReasonBytes/2+1) + `"}`),
			want: "reason exceeds",
		},
		{
			name: "newline in reason",
			raw:  []byte(`{"label":"met","reason":"line 1\nline 2"}`),
			want: "plain single-line text",
		},
		{
			name: "tab in reason",
			raw:  []byte(`{"label":"met","reason":"col1\tcol2"}`),
			want: "plain single-line text",
		},
		{
			name: "NUL escape in reason",
			raw:  []byte(`{"label":"met","reason":"ok\u0000bad"}`),
			want: "plain single-line text",
		},
		{
			name: "ANSI escape in reason",
			raw:  []byte(`{"label":"met","reason":"\u001b[31mred\u001b[0m"}`),
			want: "plain single-line text",
		},
		{
			name: "bidi override in reason",
			raw:  []byte("{\"label\":\"met\",\"reason\":\"ok\u202ebad\"}"),
			want: "plain single-line text",
		},
		{
			name: "unicode line separator in reason",
			raw:  []byte("{\"label\":\"met\",\"reason\":\"line1\u2028line2\"}"),
			want: "plain single-line text",
		},
		{
			name: "top-level JSON null",
			raw:  []byte(`null`),
			want: "single JSON object",
		},
		{
			name: "top-level JSON array",
			raw:  []byte(`[{"label":"met","reason":"ok"}]`),
			want: "single JSON object",
		},
		{
			name: "top-level JSON string",
			raw:  []byte(`"met"`),
			want: "single JSON object",
		},
		{
			name: "markdown code fence around JSON",
			raw:  []byte("```json\n{\"label\":\"met\",\"reason\":\"ok\"}\n```"),
			want: "malformed scorer reply JSON",
		},
		{
			name: "trailing second JSON object",
			raw:  []byte(`{"label":"met","reason":"ok"}{"label":"missed","reason":"no"}`),
			want: "no trailing data",
		},
		{
			name: "trailing text after JSON object",
			raw:  []byte(`{"label":"met","reason":"ok"} thanks`),
			want: "no trailing data",
		},
		{
			name: "truncated JSON",
			raw:  []byte(`{"label":"met","reason":"ok"`),
			want: "malformed scorer reply JSON",
		},
		{
			name: "trailing comma in JSON",
			raw:  []byte(`{"label":"met","reason":"ok",}`),
			want: "malformed scorer reply JSON",
		},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseScorerResult(tc.raw, rubric); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ParseScorerResult(%q) error = %v, want substring %q", string(tc.raw), err, tc.want)
			}
		})
	}

	t.Run("zero-value invalid rubric fails closed", func(t *testing.T) {
		if _, err := ParseScorerResult([]byte(`{"label":"met","reason":"ok"}`), Scorer{}); err == nil || !strings.Contains(err.Error(), "invalid scorer rubric") {
			t.Fatalf("ParseScorerResult(empty rubric) error = %v", err)
		}
	})

	t.Run("Scorer.Validate rejects invalid struct fields", func(t *testing.T) {
		valid, err := ParseScorer("quality", designExampleScorer)
		if err != nil {
			t.Fatal(err)
		}
		badCases := []struct {
			name   string
			mutate func(*Scorer)
		}{
			{"bad id", func(s *Scorer) { s.ID = "../bad" }},
			{"bad harness", func(s *Scorer) { s.Harness = "unknown" }},
			{"bad model whitespace", func(s *Scorer) { s.Model = " gpt-5 " }},
			{"bad sampling rate", func(s *Scorer) { s.SamplingRate = 101 }},
			{"empty rubric", func(s *Scorer) { s.Rubric = "   " }},
			{"oversized rubric", func(s *Scorer) { s.Rubric = strings.Repeat("x", MaxScorerFileBytes+1) }},
			{"bare CR in rubric", func(s *Scorer) { s.Rubric = "a\rb" }},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				s := valid
				tc.mutate(&s)
				if err := s.Validate(); err == nil {
					t.Fatalf("Validate() succeeded for %s, want error", tc.name)
				}
			})
		}
	})
}

func TestConsolidatedPipelineScorerResolutionAndInheritance(t *testing.T) {
	strictScorer := `---
name: Strict review
harness: claude
model: claude-opus-4-6
passing_score: 1
labels:
  - {value: miss, score: 0}
  - {value: hit, score: 1}
---
Check every acceptance criterion strictly.
`
	dir := writeFiles(t, map[string]string{
		"agents/implement.md": "---\nharness: claude\nmodel: sonnet\n---\nImplement the change.\n",
		"scorers/quality.md":  designExampleScorer,
		"scorers/strict.md":   strictScorer,
		"factory.yaml": `schema_version: "1"
name: scored-team
pipelines:
  unscored:
    description: Root without scorers means off.
    steps:
      - name: implement
        agent: implement

  unscored-explicit:
    description: Root with empty list means off.
    scorers: []
    steps:
      - name: implement
        agent: implement

  base:
    description: Root with one scorer.
    scorers: [quality]
    steps:
      - name: implement
        agent: implement

  inherited:
    extends: base
    timeout: 20m

  grandchild-inherited:
    extends: inherited
    harness: agy
    model: gemini-4-neon-high

  disabled:
    extends: base
    scorers: []

  grandchild-stays-disabled:
    extends: disabled
    timeout: 10m

  re-enabled:
    extends: disabled
    scorers: [strict]

  overridden:
    extends: base
    scorers: [strict]

  child-opt-in:
    extends: unscored
    scorers: [quality]
`,
	})

	loaded, err := Load(dir)
	if err != nil {
		t.Fatalf("Load error = %v", err)
	}

	if len(loaded.Scorers) != 2 {
		t.Fatalf("loaded.Scorers len = %d, want 2", len(loaded.Scorers))
	}
	if loaded.Scorers["quality"].SamplingRate != 25 || loaded.Scorers["strict"].SamplingRate != 100 {
		t.Fatalf("sampling rates = (%d, %d)", loaded.Scorers["quality"].SamplingRate, loaded.Scorers["strict"].SamplingRate)
	}

	wantScorers := map[string][]string{
		"unscored":                  nil,
		"unscored-explicit":         nil,
		"base":                      {"quality"},
		"inherited":                 {"quality"},
		"grandchild-inherited":      {"quality"},
		"disabled":                  nil,
		"grandchild-stays-disabled": nil,
		"re-enabled":                {"strict"},
		"overridden":                {"strict"},
		"child-opt-in":              {"quality"},
	}
	for name, want := range wantScorers {
		preset, ok := loaded.Pipeline(name)
		if !ok {
			t.Fatalf("missing pipeline %q", name)
		}
		if !slices.Equal(preset.Scorers, want) {
			t.Fatalf("pipeline %q Scorers = %v, want %v", name, preset.Scorers, want)
		}
	}

	// Builder harness/model overrides must never alter scorer harness/model,
	// and parent Needs/Files must not include scorer harnesses or rubric files.
	base := loaded.Presets["base"]
	overridden := base.WithOverride("pi", "custom-model")
	if !slices.Equal(overridden.Scorers, []string{"quality"}) {
		t.Fatalf("WithOverride Scorers = %v, want [quality]", overridden.Scorers)
	}
	if loaded.Scorers["quality"].Harness != "codex" || loaded.Scorers["quality"].Model != "" {
		t.Fatalf("scorer mutated by builder override: %+v", loaded.Scorers["quality"])
	}
	if needs := loaded.Needs(base); !slices.Equal(needs, []string{"claude"}) {
		t.Fatalf("Needs(base) = %v, want [claude] (must exclude scorer harness codex)", needs)
	}
	if _, leaked := loaded.Files["scorers/quality.md"]; leaked {
		t.Fatalf("scorers/quality.md leaked into Factory.Files")
	}
}

func TestConsolidatedPipelineScorerValidationErrors(t *testing.T) {
	validStep := "    description: Valid.\n    steps:\n      - name: work\n        run: echo ok\n"

	cases := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{
			name: "unknown scorer reference",
			files: map[string]string{
				"factory.yaml": "schema_version: \"1\"\npipelines:\n  default:\n    scorers: [missing]\n" + validStep,
			},
			want: `scorer "missing" is not in scorers/`,
		},
		{
			name: "multiple scorers rejected",
			files: map[string]string{
				"scorers/a.md": designExampleScorer,
				"scorers/b.md": designExampleScorer,
				"factory.yaml": "schema_version: \"1\"\npipelines:\n  default:\n    scorers: [a, b]\n" + validStep,
			},
			want: "at most one scorer per pipeline",
		},
		{
			name: "scalar scorer reference rejected",
			files: map[string]string{
				"scorers/quality.md": designExampleScorer,
				"factory.yaml":       "schema_version: \"1\"\npipelines:\n  default:\n    scorers: quality\n" + validStep,
			},
			want: "scorers must be a list",
		},
		{
			name: "null scorer field rejected",
			files: map[string]string{
				"scorers/quality.md": designExampleScorer,
				"factory.yaml":       "schema_version: \"1\"\npipelines:\n  default:\n    scorers:\n" + validStep,
			},
			want: "scorers must be a list",
		},
		{
			name: "non-string scorer item rejected",
			files: map[string]string{
				"scorers/quality.md": designExampleScorer,
				"factory.yaml":       "schema_version: \"1\"\npipelines:\n  default:\n    scorers: [123]\n" + validStep,
			},
			want: "scorer reference must be a string file stem",
		},
		{
			name: "scorer reference with .md extension rejected",
			files: map[string]string{
				"scorers/quality.md": designExampleScorer,
				"factory.yaml":       "schema_version: \"1\"\npipelines:\n  default:\n    scorers: [quality.md]\n" + validStep,
			},
			want: "file stem without directory or .md suffix",
		},
		{
			name: "scorer reference with directory prefix rejected",
			files: map[string]string{
				"scorers/quality.md": designExampleScorer,
				"factory.yaml":       "schema_version: \"1\"\npipelines:\n  default:\n    scorers: [scorers/quality]\n" + validStep,
			},
			want: "file stem without directory or .md suffix",
		},
		{
			name: "invalid scorer file rejected even when unreferenced",
			files: map[string]string{
				"scorers/broken.md": "---\nharness: codex\n---\nMissing labels and threshold.\n",
				"factory.yaml":      "schema_version: \"1\"\npipelines:\n  default:\n" + validStep,
			},
			want: "scorer: broken: front matter: passing_score is required",
		},
		{
			name: "directory pipeline cannot opt into scorers",
			files: map[string]string{
				"scorers/quality.md":     designExampleScorer,
				"pipelines/default.yaml": "description: Dir.\nscorers: [quality]\nsteps:\n  - name: work\n    run: echo ok\n",
			},
			want: "scorers is only supported in factory.yaml",
		},
		{
			name: "invalid scorer filename in scorers directory rejected",
			files: map[string]string{
				"scorers/bad name.md": designExampleScorer,
				"factory.yaml":        "schema_version: \"1\"\npipelines:\n  default:\n" + validStep,
			},
			want: `invalid file name "bad name.md"`,
		},
		{
			name: "duplicate scorers key in factory.yaml rejected",
			files: map[string]string{
				"scorers/quality.md": designExampleScorer,
				"factory.yaml":       "schema_version: \"1\"\npipelines:\n  default:\n    scorers: [quality]\n    scorers: []\n" + validStep,
			},
			want: `duplicate key "pipelines.default.scorers"`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Load(writeFiles(t, tc.files)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Load() error = %v, want substring %q", err, tc.want)
			}
		})
	}

	t.Run("empty scorers directory is harmless when unused", func(t *testing.T) {
		dir := writeFiles(t, map[string]string{
			"factory.yaml":     "schema_version: \"1\"\npipelines:\n  default:\n" + validStep,
			"scorers/.gitkeep": "",
		})
		loaded, err := Load(dir)
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if loaded.Scorers != nil || loaded.Presets["default"].Scorers != nil {
			t.Fatalf("Scorers = (%v, %v), want (nil, nil)", loaded.Scorers, loaded.Presets["default"].Scorers)
		}
	})

	t.Run("non-directory scorers path rejected", func(t *testing.T) {
		dir := writeFiles(t, map[string]string{
			"factory.yaml": "schema_version: \"1\"\npipelines:\n  default:\n" + validStep,
			"scorers":      "not a directory",
		})
		if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "scorers must be a directory") {
			t.Fatalf("Load() error = %v", err)
		}
	})

	t.Run("symlink scorer file rejected", func(t *testing.T) {
		dir := writeFiles(t, map[string]string{
			"factory.yaml": "schema_version: \"1\"\npipelines:\n  default:\n    scorers: [quality]\n" + validStep,
		})
		if err := os.MkdirAll(filepath.Join(dir, ScorersDir), 0o700); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(t.TempDir(), "quality.md")
		if err := os.WriteFile(target, []byte(designExampleScorer), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(dir, ScorersDir, "quality.md")); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "must be a regular file") {
			t.Fatalf("Load(symlink scorer) error = %v", err)
		}
	})
}

func TestPublicLoadScorerOptInContract(t *testing.T) {
	t.Run("consolidated factory.yaml supports explicit scorer opt-in and empty disable", func(t *testing.T) {
		dir := writeFiles(t, map[string]string{
			"scorers/quality.md": designExampleScorer,
			"factory.yaml": `schema_version: "1"
pipelines:
  default:
    description: Opted in.
    scorers: [quality]
    steps:
      - name: work
        run: echo ok
  off:
    extends: default
    scorers: []
`,
		})
		loaded, err := Load(dir)
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if !slices.Equal(loaded.Presets["default"].Scorers, []string{"quality"}) {
			t.Fatalf("default scorers = %v, want [quality]", loaded.Presets["default"].Scorers)
		}
		if len(loaded.Presets["off"].Scorers) != 0 {
			t.Fatalf("off scorers = %v, want empty", loaded.Presets["off"].Scorers)
		}
	})

	t.Run("directory pipeline rejects scorers in public Load", func(t *testing.T) {
		dir := writeFiles(t, map[string]string{
			"pipelines/default.yaml": "description: Test.\nscorers: [quality]\nsteps:\n  - name: work\n    run: echo ok\n",
		})
		if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "scorers is only supported in factory.yaml") {
			t.Fatalf("Load() error = %v, want scorers is only supported in factory.yaml", err)
		}
	})

	t.Run("existing factories without scorers keep working with scoring off", func(t *testing.T) {
		dir := writeFiles(t, map[string]string{
			"factory.yaml": "schema_version: \"1\"\npipelines:\n  default:\n    description: Test.\n    steps:\n      - name: work\n        run: echo ok\n",
		})
		loaded, err := Load(dir)
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if loaded.Scorers != nil || loaded.Presets["default"].Scorers != nil {
			t.Fatalf("unexpected scorer state: factory.Scorers=%v preset.Scorers=%v", loaded.Scorers, loaded.Presets["default"].Scorers)
		}
	})
}

func TestShouldSampleScorerStabilityAndRates(t *testing.T) {
	// Rate 0 always false; rate 100 always true.
	for i := range 200 {
		runID := fmt.Sprintf("run_%024x", i)
		if ShouldSampleScorer(runID, "quality", 0) {
			t.Fatalf("rate=0 sampled %s", runID)
		}
		if !ShouldSampleScorer(runID, "quality", 100) {
			t.Fatalf("rate=100 skipped %s", runID)
		}
	}
	if ShouldSampleScorer("", "quality", 100) || ShouldSampleScorer("run_000000000000000000000001", "", 100) {
		t.Fatal("empty runID or scorerID must not sample")
	}

	// Intermediate rate: deterministic across repeated calls, monotonic with rate,
	// and produces both sampled-in and sampled-out outcomes across 500 runs.
	var sampled25, sampled50 int
	for i := range 500 {
		runID := fmt.Sprintf("run_%024x", i)
		first := ShouldSampleScorer(runID, "quality", 25)
		second := ShouldSampleScorer(runID, "quality", 25)
		if first != second {
			t.Fatalf("sampling decision not stable for %s", runID)
		}
		s50 := ShouldSampleScorer(runID, "quality", 50)
		if first && !s50 {
			t.Fatalf("sampling not monotonic for %s: rate 25=true, rate 50=false", runID)
		}
		if first {
			sampled25++
		}
		if s50 {
			sampled50++
		}
	}
	if sampled25 == 0 || sampled25 == 500 {
		t.Fatalf("rate=25 sampled %d/500, expected intermediate split", sampled25)
	}
	if sampled50 <= sampled25 || sampled50 == 500 {
		t.Fatalf("rate=50 sampled %d/500 (rate=25 was %d/500)", sampled50, sampled25)
	}
}

func TestScorerAgentMarkdownRoundTripsTrickyModels(t *testing.T) {
	for _, model := range []string{
		"gpt-5-codex",
		"provider: model",
		"foo #fast",
		"[beta]",
		`quote"model`,
	} {
		t.Run(model, func(t *testing.T) {
			raw := fmt.Sprintf("---\nharness: codex\nmodel: %q\npassing_score: 1\nlabels:\n  - {value: miss, score: 0}\n  - {value: hit, score: 1}\n---\nCheck fit.\n", model)
			s, err := ParseScorer("quality", raw)
			if err != nil {
				t.Fatalf("ParseScorer(%q): %v", model, err)
			}
			agent, err := harness.ParseAgent(s.ID, s.AgentMarkdown())
			if err != nil {
				t.Fatalf("harness.ParseAgent(AgentMarkdown) for %q: %v", model, err)
			}
			if agent.Harness != "codex" || agent.Model != model {
				t.Fatalf("round-trip agent = %+v, want harness=codex model=%q", agent, model)
			}
		})
	}
}
