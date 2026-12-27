package harness

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestOpenCodeRegistryAndCommand(t *testing.T) {
	found, ok := Find("opencode")
	if !ok || found.Name() != "opencode" {
		t.Fatalf("Find(opencode) = %v, %v", found, ok)
	}
	if got := strings.Join(Names(), ", "); got != "agy, claude, codex, opencode, pi" {
		t.Fatalf("Names() = %q, want %q", got, "agy, claude, codex, opencode, pi")
	}
	lookPath := func(name string) (string, error) {
		if name == "opencode" {
			return "/usr/bin/opencode", nil
		}
		return "", errors.New("not found")
	}
	if got := Installed(lookPath); !slices.Equal(got, []string{"opencode"}) {
		t.Fatalf("Installed() = %v, want [opencode]", got)
	}

	agent, err := ParseAgent("work", "---\nharness: opencode\nmodel: cliproxy/glm-5.4\ncommand: /opt/bin/opencode\n---\nImplement it.\n")
	if err != nil {
		t.Fatalf("ParseAgent() error = %v", err)
	}
	args, stdin := agent.Command("Rules.", "Fix it.")
	wantArgs := []string{"/opt/bin/opencode", "run", "--format", "json", "--model", "cliproxy/glm-5.4"}
	wantStdin := "Rules.\n\n# The task\n\nFix it."
	if !slices.Equal(args, wantArgs) || stdin != wantStdin {
		t.Fatalf("agent.Command() = %q, %q; want %q, %q", args, stdin, wantArgs, wantStdin)
	}

	if emptyArgs, _ := (OpenCode{}).Command(Request{System: "Rules.", Prompt: "Fix it."}); slices.Contains(emptyArgs, "--model") {
		t.Fatalf("empty model still passed --model: %q", emptyArgs)
	}
}

func TestOpenCodeFormatTextAndPassthrough(t *testing.T) {
	stream := strings.Join([]string{
		`{"type":"step_start","sessionID":"ses_1","part":{"type":"step-start"}}`,
		`{"type":"reasoning","sessionID":"ses_1","part":{"type":"reasoning","text":"thinking..."}}`,
		`{"type":"text","sessionID":"ses_1","part":{"type":"text","text":"  Updated file:///work/foo.go.\n"}}`,
		`{"type":"background_wait","sessionID":"ses_1","jobs":[]}`,
		`{"type":"step_start","sessionID":"ses_1","part":{"type":"step-start"}}`,
		`not json at all`,
		`{"type":"other","value":1}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	usage, err := OpenCode{}.Format(strings.NewReader(stream), &out, "/work")
	if err != nil {
		t.Fatal(err)
	}
	if usage != nil {
		t.Fatalf("usage = %+v, want nil", usage)
	}
	want := strings.Join([]string{
		"OpenCode started",
		"Updated foo.go.",
		"not json at all",
		`{"type":"other","value":1}`,
	}, "\n") + "\n"
	if out.String() != want {
		t.Fatalf("output =\n%s\nwant\n%s", out.String(), want)
	}
}

func TestOpenCodeFormatToolUseAndErrors(t *testing.T) {
	stream := strings.Join([]string{
		`{"type":"tool_use","part":{"type":"tool","tool":"bash","state":{"status":"pending","input":{"command":"ls"}}}}`,
		`{"type":"tool_use","part":{"type":"tool","tool":"bash","state":{"status":"running","input":{"command":"ls"}}}}`,
		`{"type":"tool_use","part":{"type":"tool","tool":"bash","state":{"status":"completed","input":{"command":"go test ./...\nextra"}}}}`,
		`{"type":"tool_use","part":{"type":"tool","tool":"read","state":{"status":"completed","input":{"filePath":"/work/a.go"}}}}`,
		`{"type":"tool_use","part":{"type":"tool","tool":"read","state":{"status":"completed","input":{"path":"/work/b.go"}}}}`,
		`{"type":"tool_use","part":{"type":"tool","tool":"edit","state":{"status":"completed","input":{"filePath":"/work/c.go"}}}}`,
		`{"type":"tool_use","part":{"type":"tool","tool":"multiedit","state":{"status":"completed","input":{"path":"/work/d.go"}}}}`,
		`{"type":"tool_use","part":{"type":"tool","tool":"write","state":{"status":"completed","input":{"filePath":"/work/e.go"}}}}`,
		`{"type":"tool_use","part":{"type":"tool","tool":"patch","state":{"status":"completed","input":{"filePath":"/work/f.go"}}}}`,
		`{"type":"tool_use","part":{"type":"tool","tool":"apply_patch","state":{"status":"completed","input":{}}}}`,
		`{"type":"tool_use","part":{"type":"tool","tool":"grep","state":{"status":"completed","input":{"pattern":"OpenCode"}}}}`,
		`{"type":"tool_use","part":{"type":"tool","tool":"glob","state":{"status":"completed","input":{"pattern":"*.go","path":"/work"}}}}`,
		`{"type":"tool_use","part":{"type":"tool","tool":"list","state":{"status":"completed","input":{"path":"/work/internal"}}}}`,
		`{"type":"tool_use","part":{"type":"tool","tool":"ls","state":{"status":"completed","input":{"path":"/work/cmd"}}}}`,
		`{"type":"tool_use","part":{"type":"tool","tool":"webfetch","state":{"status":"completed","input":{"url":"https://example.com"}}}}`,
		`{"type":"tool_use","part":{"type":"tool","tool":"websearch","state":{"status":"completed","input":{"query":"machinist"}}}}`,
		`{"type":"tool_use","part":{"type":"tool","tool":"task","state":{"status":"completed","input":{"description":"check tests"}}}}`,
		`{"type":"tool_use","part":{"type":"tool","tool":"todowrite","state":{"status":"completed","input":{}}}}`,
		`{"type":"tool_use","part":{"type":"tool","tool":"mcp_linear_get_issue","state":{"status":"completed","input":{}}}}`,
		`{"type":"tool_use","part":{"type":"tool","tool":"bash","state":{"status":"error","input":{"command":"false"},"error":"exit status 1\nboom"}}}`,
		`{"type":"tool_use","part":{"type":"tool","tool":"read","state":{"status":"error","input":{"filePath":"/work/missing.go"}}}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	if _, err := (OpenCode{}).Format(strings.NewReader(stream), &out, "/work"); err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		ActionPrefix + "Run go test ./...",
		ActionPrefix + "Read a.go",
		ActionPrefix + "Read b.go",
		ActionPrefix + "Edit c.go",
		ActionPrefix + "Edit d.go",
		ActionPrefix + "Write e.go",
		ActionPrefix + "Edit f.go",
		ActionPrefix + "Apply patch",
		ActionPrefix + "Search for OpenCode",
		ActionPrefix + "Find *.go/work",
		ActionPrefix + "List internal",
		ActionPrefix + "List cmd",
		ActionPrefix + "Fetch https://example.com",
		ActionPrefix + "Search the web for machinist",
		ActionPrefix + "Start a subagent: check tests",
		ActionPrefix + "Update the plan",
		ActionPrefix + "Use mcp_linear_get_issue",
		ActionPrefix + "Run false",
		"  failed: exit status 1",
		ActionPrefix + "Read missing.go",
		"  failed: read",
	}, "\n") + "\n"
	if out.String() != want {
		t.Fatalf("output =\n%s\nwant\n%s", out.String(), want)
	}
}

func TestOpenCodeFormatTelemetryAndControlEvents(t *testing.T) {
	t.Run("accumulates multi-turn tokens and cost", func(t *testing.T) {
		stream := strings.Join([]string{
			`{"type":"step_finish","part":{"type":"step-finish","reason":"tool-calls","tokens":{"total":185,"input":100,"output":20,"reasoning":5,"cache":{"read":50,"write":10}},"cost":0.002}}`,
			`{"type":"step_finish","part":{"type":"step-finish","reason":"stop","tokens":{"total":340,"input":200,"output":40,"cache":{"read":100,"write":0}},"cost":0.003}}`,
		}, "\n") + "\n"
		var out bytes.Buffer
		usage, err := OpenCode{}.Format(strings.NewReader(stream), &out, "/work")
		if err != nil {
			t.Fatal(err)
		}
		if out.String() != "Finished after 2 turns\n" {
			t.Fatalf("output = %q, want %q", out.String(), "Finished after 2 turns\n")
		}
		if usage == nil || usage.Tokens != 525 || usage.Cost != 0.005 || usage.CostUnknown {
			t.Fatalf("usage = %+v", usage)
		}
	})

	t.Run("explicit zero cost stays known", func(t *testing.T) {
		stream := `{"type":"step_finish","part":{"type":"step-finish","reason":"stop","tokens":{"input":10,"output":5},"cost":0}}` + "\n"
		var out bytes.Buffer
		usage, err := OpenCode{}.Format(strings.NewReader(stream), &out, "/work")
		if err != nil {
			t.Fatal(err)
		}
		if usage == nil || usage.Tokens != 15 || usage.Cost != 0 || usage.CostUnknown {
			t.Fatalf("usage = %+v", usage)
		}
	})

	t.Run("missing cost marks CostUnknown and total fallback works", func(t *testing.T) {
		stream := `{"type":"step_finish","part":{"type":"step-finish","reason":"stop","tokens":{"total":42}}}` + "\n"
		var out bytes.Buffer
		usage, err := OpenCode{}.Format(strings.NewReader(stream), &out, "/work")
		if err != nil {
			t.Fatal(err)
		}
		if usage == nil || usage.Tokens != 42 || usage.Cost != 0 || !usage.CostUnknown {
			t.Fatalf("usage = %+v", usage)
		}
	})

	t.Run("error and retry events extract messages", func(t *testing.T) {
		stream := strings.Join([]string{
			`{"type":"error","error":{"data":{"message":"v1 auth failed\nmore"}}}`,
			`{"type":"error","error":{"message":"v2 rate limited"}}`,
			`{"type":"error","error":"plain error"}`,
			`{"type":"retry","error":{"message":"retrying after 429\nwait"}}`,
		}, "\n") + "\n"
		var out bytes.Buffer
		if _, err := (OpenCode{}).Format(strings.NewReader(stream), &out, "/work"); err != nil {
			t.Fatal(err)
		}
		want := strings.Join([]string{
			"Stopped: v1 auth failed",
			"Stopped: v2 rate limited",
			"Stopped: plain error",
			"Retrying: retrying after 429",
		}, "\n") + "\n"
		if out.String() != want {
			t.Fatalf("output =\n%s\nwant\n%s", out.String(), want)
		}
	})
}
