package factory

import (
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/ship"
)

// loopFactory is a factory with a check agent and one pipeline named "loop".
func loopFactory(pipeline string) map[string]string {
	return map[string]string{
		"agents/check.md":   "---\nharness: codex\nmodel: gpt-5\n---\nCheck the branch.\n",
		"presets/loop.yaml": pipeline,
	}
}

func TestLoopStepParses(t *testing.T) {
	pipeline := `description: Review in a loop until check accepts.
steps:
  - name: checkout
    run: checkout.sh
  - name: review-loop
    loop:
      max_iterations: 5
      steps:
        - name: review
          run: review.sh
        - name: revise
          run: revise.sh
        - name: check
          agent: check
  - name: publish
    run: publish.sh
`
	factory, err := Load(writeFiles(t, loopFactory(pipeline)))
	if err != nil {
		t.Fatalf("Load() err = %v", err)
	}
	loop := factory.Presets["loop"].Steps[1]
	if !loop.IsLoop() {
		t.Fatalf("step is not a loop: %+v", loop)
	}
	if loop.Loop.MaxIterations != 5 {
		t.Fatalf("MaxIterations = %d", loop.Loop.MaxIterations)
	}
	// Defaults: review.json / verdict / accepted, on_exhaust fail.
	if loop.Loop.BreakWhen.File != ship.ReviewFile || loop.Loop.BreakWhen.Key != "verdict" || loop.Loop.BreakWhen.Value != ship.Accepted {
		t.Fatalf("BreakWhen = %+v", loop.Loop.BreakWhen)
	}
	if loop.Loop.OnExhaust != "fail" {
		t.Fatalf("OnExhaust = %q", loop.Loop.OnExhaust)
	}
	if len(loop.Loop.Steps) != 3 {
		t.Fatalf("children = %+v", loop.Loop.Steps)
	}
	// The agent child expands to its run command. Its harness/model live on the
	// agent definition, not the step, so the step carries none here.
	check := loop.Loop.Steps[2]
	if check.Run != "machinist agent check" || check.Harness != "" || check.Model != "" {
		t.Fatalf("check child = %+v", check)
	}
	if loop.Loop.Steps[0].Run != "review.sh" {
		t.Fatalf("review child = %+v", loop.Loop.Steps[0])
	}
}

func TestLoopStepCustomBreakAndExhaust(t *testing.T) {
	pipeline := `description: Loop with a custom break and continue.
steps:
  - name: work
    loop:
      max_iterations: 3
      break_when:
        file: status.json
        key: ready
        value: "yes"
      on_exhaust: continue
      steps:
        - name: do
          run: do.sh
`
	factory, err := Load(writeFiles(t, loopFactory(pipeline)))
	if err != nil {
		t.Fatalf("Load() err = %v", err)
	}
	loop := factory.Presets["loop"].Steps[0].Loop
	if loop.BreakWhen.File != "status.json" || loop.BreakWhen.Key != "ready" || loop.BreakWhen.Value != "yes" {
		t.Fatalf("BreakWhen = %+v", loop.BreakWhen)
	}
	if loop.OnExhaust != "continue" {
		t.Fatalf("OnExhaust = %q", loop.OnExhaust)
	}
}

func TestLoopStepAllowsGateChild(t *testing.T) {
	pipeline := `description: Loop with a gate inside.
steps:
  - name: checkout
    run: checkout.sh
  - name: work
    loop:
      max_iterations: 2
      steps:
        - name: do
          run: do.sh
        - name: approve
          gate: Continue?
  - name: done
    run: done.sh
`
	factory, err := Load(writeFiles(t, loopFactory(pipeline)))
	if err != nil {
		t.Fatalf("Load() err = %v", err)
	}
	gate := factory.Presets["loop"].Steps[1].Loop.Steps[1]
	if gate.Gate == nil || gate.Gate.Message != "Continue?" {
		t.Fatalf("gate child = %+v", gate)
	}
}

func TestLoopStepValidationErrors(t *testing.T) {
	for _, tc := range []struct{ name, pipeline, want string }{
		{
			name: "max_iterations must be positive",
			pipeline: `description: x.
steps:
  - name: work
    loop:
      max_iterations: 0
      steps:
        - name: do
          run: do.sh
`,
			want: "max_iterations must be at least 1",
		},
		{
			name: "empty loop body",
			pipeline: `description: x.
steps:
  - name: work
    loop:
      max_iterations: 2
      steps: []
`,
			want: "a loop needs at least one step",
		},
		{
			name: "invalid on_exhaust",
			pipeline: `description: x.
steps:
  - name: work
    loop:
      max_iterations: 2
      on_exhaust: maybe
      steps:
        - name: do
          run: do.sh
`,
			want: "on_exhaust must be fail or continue",
		},
		{
			name: "loop combined with run",
			pipeline: `description: x.
steps:
  - name: work
    run: do.sh
    loop:
      max_iterations: 2
      steps:
        - name: do
          run: do.sh
`,
			want: "loop cannot be combined with agent, run, gate, or trigger",
		},
		{
			name: "loop combined with gate",
			pipeline: `description: x.
steps:
  - name: work
    gate: go?
    loop:
      max_iterations: 2
      steps:
        - name: do
          run: do.sh
`,
			want: "loop cannot be combined with agent, run, gate, or trigger",
		},
		{
			name: "harness at loop level",
			pipeline: `description: x.
steps:
  - name: work
    harness: codex
    loop:
      max_iterations: 2
      steps:
        - name: do
          run: do.sh
`,
			want: "loop steps cannot set harness or model at the loop level",
		},
		{
			name: "timeout at loop level",
			pipeline: `description: x.
steps:
  - name: work
    timeout: 5m
    loop:
      max_iterations: 2
      steps:
        - name: do
          run: do.sh
`,
			want: "put timeout on the loop's steps, not at the loop step",
		},
		{
			name: "nested loop",
			pipeline: `description: x.
steps:
  - name: outer
    loop:
      max_iterations: 2
      steps:
        - name: inner
          loop:
            max_iterations: 2
            steps:
              - name: do
                run: do.sh
`,
			want: "loops cannot be nested",
		},
		{
			name: "before/after inside loop",
			pipeline: `description: x.
steps:
  - name: work
    loop:
      max_iterations: 2
      steps:
        - name: do
          run: do.sh
          after: checkout
`,
			want: "before and after are not allowed inside a loop",
		},
		{
			name: "invalid break file",
			pipeline: `description: x.
steps:
  - name: work
    loop:
      max_iterations: 2
      break_when:
        file: "../escape.json"
      steps:
        - name: do
          run: do.sh
`,
			want: "invalid loop.break_when.file",
		},
		{
			name: "duplicate child name",
			pipeline: `description: x.
steps:
  - name: work
    loop:
      max_iterations: 2
      steps:
        - name: do
          run: do.sh
        - name: do
          run: other.sh
`,
			want: "step do is listed twice",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(writeFiles(t, loopFactory(tc.pipeline)))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestLoopStepWithOverrideAppliesToChildren(t *testing.T) {
	pipeline := `description: Loop override.
steps:
  - name: work
    loop:
      max_iterations: 2
      steps:
        - name: do
          run: do.sh
        - name: approve
          gate: Continue?
`
	factory, err := Load(writeFiles(t, loopFactory(pipeline)))
	if err != nil {
		t.Fatalf("Load() err = %v", err)
	}
	preset := factory.Presets["loop"]
	overridden := preset.WithOverride("claude", "opus")
	loop := overridden.Steps[0].Loop
	if loop == nil {
		t.Fatal("override dropped the loop")
	}
	// The run child gets the run-level override; the gate child does not.
	if loop.Steps[0].Harness != "claude" || loop.Steps[0].Model != "opus" {
		t.Fatalf("run child override = %+v", loop.Steps[0])
	}
	if loop.Steps[1].Gate == nil || loop.Steps[1].Harness != "" || loop.Steps[1].Model != "" {
		t.Fatalf("gate child should not get harness/model: %+v", loop.Steps[1])
	}
	// The original preset is not mutated by the override (deep clone).
	if preset.Steps[0].Loop.Steps[0].Model != "" {
		t.Fatalf("override mutated the original preset: %+v", preset.Steps[0].Loop.Steps[0])
	}
}
