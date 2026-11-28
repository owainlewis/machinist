package controlplane

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/runner"
)

func TestStepsFitInATokenSkipsGates(t *testing.T) {
	preset := factory.Preset{
		Name:    "deploy",
		Timeout: 2 * time.Hour,
		Steps: []runner.Step{
			{Name: "checkout", Run: "checkout.sh", TimeoutMillis: (10 * time.Minute).Milliseconds()},
			{Name: "deploy-staging", Run: "deploy.sh staging", TimeoutMillis: (30 * time.Minute).Milliseconds()},
			{
				Name: "approve-prod",
				Gate: &runner.Gate{
					Message:       "Promote to production?",
					TimeoutMillis: (72 * time.Hour).Milliseconds(),
					Details:       "smoke.md",
				},
			},
			{Name: "deploy-prod", Run: "deploy.sh prod", TimeoutMillis: (30 * time.Minute).Milliseconds()},
		},
	}
	if err := stepsFitInAToken("deploy", preset, 2*time.Hour); err != nil {
		t.Fatalf("stepsFitInAToken rejected preset with 72h gate: %v", err)
	}

	// Non-gate step without its own timeout still fails when run timeout > 1h.
	preset.Steps[3].TimeoutMillis = 0
	if err := stepsFitInAToken("deploy", preset, 2*time.Hour); err == nil {
		t.Fatal("expected stepsFitInAToken to reject non-gate step exceeding 1h token lifetime")
	}
}

func TestPresetsEqualComparesGateValues(t *testing.T) {
	makePreset := func(gate *runner.Gate) factory.Preset {
		return factory.Preset{
			Name:        "deploy",
			Description: "Deploy.",
			Steps: []runner.Step{
				{Name: "checkout", Run: "checkout.sh"},
				{Name: "approve", Gate: gate},
				{Name: "finish", Run: "finish.sh"},
			},
		}
	}

	a := makePreset(&runner.Gate{Message: "Promote?", TimeoutMillis: (24 * time.Hour).Milliseconds(), Details: "smoke.md"})
	b := makePreset(&runner.Gate{Message: "Promote?", TimeoutMillis: (24 * time.Hour).Milliseconds(), Details: "smoke.md"})
	if !presetsEqual(a, b) {
		t.Fatal("distinct *runner.Gate pointers with equal values should compare equal")
	}

	c := makePreset(&runner.Gate{Message: "Promote now?", TimeoutMillis: (24 * time.Hour).Milliseconds(), Details: "smoke.md"})
	if presetsEqual(a, c) {
		t.Fatal("presetsEqual failed to detect gate message change")
	}

	d := makePreset(&runner.Gate{Message: "Promote?", TimeoutMillis: (12 * time.Hour).Milliseconds(), Details: "smoke.md"})
	if presetsEqual(a, d) {
		t.Fatal("presetsEqual failed to detect gate timeout change")
	}

	e := makePreset(&runner.Gate{Message: "Promote?", TimeoutMillis: (24 * time.Hour).Milliseconds(), Details: "other.md"})
	if presetsEqual(a, e) {
		t.Fatal("presetsEqual failed to detect gate details change")
	}

	f := makePreset(nil)
	if presetsEqual(a, f) {
		t.Fatal("presetsEqual failed to detect gate vs nil gate difference")
	}
}

func TestListPresetsIncludesGateOnStepView(t *testing.T) {
	loaded := &factory.Factory{
		Presets: map[string]factory.Preset{
			"deploy": {
				Name:        "deploy",
				Description: "Deploy with gate.",
				Steps: []runner.Step{
					{Name: "checkout", Run: "checkout.sh"},
					{
						Name: "approve-prod",
						Gate: &runner.Gate{
							Message:       "Promote to production?",
							TimeoutMillis: (24 * time.Hour).Milliseconds(),
							Details:       "smoke.md",
						},
					},
					{Name: "deploy-prod", Run: "deploy.sh prod"},
				},
			},
		},
	}

	srv := &Server{
		presets: presetViews(loaded),
		factory: loaded,
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/presets", nil)
	rec := httptest.NewRecorder()
	srv.listPresets(rec, req, "tok")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Presets []presetView `json:"presets"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(resp.Presets) != 1 || len(resp.Presets[0].Steps) != 3 {
		t.Fatalf("presets = %+v", resp.Presets)
	}
	gateStep := resp.Presets[0].Steps[1]
	if gateStep.Name != "approve-prod" || gateStep.Run != "" || gateStep.Gate == nil {
		t.Fatalf("gateStep = %+v", gateStep)
	}
	if gateStep.Gate.Message != "Promote to production?" || gateStep.Gate.TimeoutMillis != (24*time.Hour).Milliseconds() || gateStep.Gate.Details != "smoke.md" {
		t.Fatalf("gateStep.Gate = %+v", gateStep.Gate)
	}
}
