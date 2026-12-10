package protocol

import (
	"math"
	"testing"
)

func TestValidControlFileName(t *testing.T) {
	valid := []string{"review.json", "merge-gate.json", "smoke_1-2.md", "a", "A0.txt"}
	for _, name := range valid {
		if !ValidControlFileName(name) {
			t.Errorf("ValidControlFileName(%q) = false, want true", name)
		}
	}
	invalid := []string{"", ".", "..", ".hidden", "../escape", "sub/file.json", `sub\file.json`, "-flag", "file name.json"}
	for _, name := range invalid {
		if ValidControlFileName(name) {
			t.Errorf("ValidControlFileName(%q) = true, want false", name)
		}
	}
}

func TestCheckpointSizeBytes(t *testing.T) {
	var nilCP *Checkpoint
	if got := nilCP.SizeBytes(); got != 0 {
		t.Fatalf("nil SizeBytes = %d, want 0", got)
	}
	empty := &Checkpoint{}
	if got := empty.SizeBytes(); got != 0 {
		t.Fatalf("empty SizeBytes = %d, want 0", got)
	}
	cp := &Checkpoint{
		FailedStep: "publish",
		HeadSHA:    "abc123",
		BaseRef:    "main",
		BaseSHA:    "def456",
		Patch:      []byte("patch-bytes"),
		Worktree:   []byte("wt"),
		ControlFiles: map[string]string{
			"review.json": `{"verdict":"accept"}`,
		},
	}
	want := len("publish") + len("abc123") + len("main") + len("def456") + len("patch-bytes") + len("wt") + len("review.json") + len(`{"verdict":"accept"}`)
	if got := cp.SizeBytes(); got != want {
		t.Fatalf("SizeBytes = %d, want %d", got, want)
	}
}

func TestTotals(t *testing.T) {
	if tokens, cost := Totals(nil); tokens != nil || cost != nil {
		t.Fatalf("Totals(nil) = (%v, %v), want (nil, nil)", tokens, cost)
	}

	t1, t2 := int64(1200), int64(3400)
	c1, c2 := 0.125, 0.375
	tokens, cost := Totals([]StageResult{
		{Name: "checkout"},
		{Name: "implement", Tokens: &t1, Cost: &c1},
		{Name: "review", Tokens: &t2},
		{Name: "publish", Cost: &c2},
	})
	if tokens == nil || *tokens != 4600 {
		t.Fatalf("tokens = %v, want 4600", tokens)
	}
	if cost == nil || math.Abs(*cost-0.5) > 1e-9 {
		t.Fatalf("cost = %v, want 0.5", cost)
	}
}
