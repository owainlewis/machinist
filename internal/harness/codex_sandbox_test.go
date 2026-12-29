package harness

import (
	"slices"
	"strings"
	"testing"
)

func TestExplicitCodexWorkspaceWriteCommand(t *testing.T) {
	agent, err := ParseAgent("implement", "---\nharness: codex\nmodel: gpt-6-luna\ncodex_sandbox: workspace-write\n---\nMake a change.\n")
	if err != nil {
		t.Fatal(err)
	}
	args, stdin := agent.Command("Rules.", "Task.")
	want := []string{"codex", "-a", "never", "exec", "--json", "--skip-git-repo-check", "--sandbox", "workspace-write", "--model", "gpt-6-luna", "-"}
	if !slices.Equal(args, want) || stdin != "Rules.\n\n# The task\n\nTask." {
		t.Fatalf("args=%q stdin=%q", args, stdin)
	}
	if slices.Contains(args, "--dangerously-bypass-approvals-and-sandbox") {
		t.Fatal("safe mode used a bypass")
	}
}

func TestCodexWorkspaceWriteRoundTripAndOverrides(t *testing.T) {
	agent, err := ParseAgentWithDefaults("implement", "---\ncodex_sandbox: workspace-write\ncommand: /opt/codex\n---\nMake a change.\n", AgentDefaults{Harness: "codex", Model: "gpt-6-luna"})
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := agent.Render()
	if err != nil {
		t.Fatal(err)
	}
	roundtrip, err := ParseAgent("implement", rendered)
	if err != nil || roundtrip != agent {
		t.Fatalf("roundtrip=%+v err=%v", roundtrip, err)
	}
	updated, err := roundtrip.Override("codex", "another-model")
	if err != nil {
		t.Fatal(err)
	}
	args, _ := updated.Command("", "task")
	if args[0] != "/opt/codex" || !slices.Contains(args, "workspace-write") || !slices.Contains(args, "another-model") || slices.Contains(args, "--dangerously-bypass-approvals-and-sandbox") {
		t.Fatalf("args=%q", args)
	}
	if _, err := roundtrip.Override("claude", ""); err == nil {
		t.Fatal("cross-harness override silently drops explicit safety")
	}
}

func TestCodexWorkspaceWriteRejectsInvalidConfig(t *testing.T) {
	for _, tc := range []struct{ name, front string }{
		{"wrong harness", "harness: claude\ncodex_sandbox: workspace-write"},
		{"unsafe", "harness: codex\ncodex_sandbox: danger-full-access"},
		{"empty", "harness: codex\ncodex_sandbox: ''"},
		{"null", "harness: codex\ncodex_sandbox:"},
		{"number", "harness: codex\ncodex_sandbox: 1"},
		{"boolean", "harness: codex\ncodex_sandbox: true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseAgent("x", "---\n"+tc.front+"\n---\nMake a change."); err == nil || !strings.Contains(err.Error(), "codex_sandbox") {
				t.Fatalf("err=%v", err)
			}
		})
	}
}
