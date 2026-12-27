package harness

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// OpenCode runs the OpenCode CLI in non-interactive JSON mode and reads its
// JSONL events. OpenCode has no separate system prompt flag, so the
// instructions come first on stdin, then the task, as with Codex.
type OpenCode struct{}

func (OpenCode) Name() string { return "opencode" }

func (OpenCode) Command(request Request) ([]string, string) {
	args := []string{"opencode", "run", "--format", "json"}
	if request.Model != "" {
		args = append(args, "--model", request.Model)
	}
	return args, request.System + "\n\n# The task\n\n" + request.Prompt
}

type openCodeEvent struct {
	Type  string `json:"type"`
	Error any    `json:"error"`
	Part  struct {
		Type   string   `json:"type"`
		Text   string   `json:"text"`
		Tool   string   `json:"tool"`
		Reason string   `json:"reason"`
		Cost   *float64 `json:"cost"`
		Tokens *struct {
			Total     int64 `json:"total"`
			Input     int64 `json:"input"`
			Output    int64 `json:"output"`
			Reasoning int64 `json:"reasoning"`
			Cache     struct {
				Read  int64 `json:"read"`
				Write int64 `json:"write"`
			} `json:"cache"`
		} `json:"tokens"`
		State struct {
			Status string         `json:"status"`
			Input  map[string]any `json:"input"`
			Error  string         `json:"error"`
		} `json:"state"`
	} `json:"part"`
}

var openCodeEvents = map[string]bool{
	"step_start":      true,
	"step_finish":     true,
	"text":            true,
	"reasoning":       true,
	"tool_use":        true,
	"error":           true,
	"retry":           true,
	"background_wait": true,
}

// Format copies OpenCode's JSON events from r to w as readable lines.
func (OpenCode) Format(r io.Reader, w io.Writer, cwd string) (*Usage, error) {
	var usage *Usage
	started := false
	turns := 0
	err := eachLine(r, w, cwd, func(line string) ([]string, bool) {
		var e openCodeEvent
		if !strings.HasPrefix(line, "{") || json.Unmarshal([]byte(line), &e) != nil || !openCodeEvents[e.Type] {
			return nil, false
		}
		switch e.Type {
		case "step_start":
			if !started {
				started = true
				return []string{"OpenCode started"}, true
			}
		case "step_finish":
			turns++
			if t := e.Part.Tokens; t != nil {
				if usage == nil {
					usage = &Usage{}
				}
				stepTokens := t.Input + t.Output + t.Reasoning + t.Cache.Read + t.Cache.Write
				if stepTokens == 0 && t.Total > 0 {
					stepTokens = t.Total
				}
				usage.Tokens += stepTokens
				if e.Part.Cost != nil {
					usage.Cost += *e.Part.Cost
				} else if stepTokens > 0 {
					usage.CostUnknown = true
				}
			}
			if e.Part.Reason == "stop" {
				return []string{fmt.Sprintf("Finished after %d turns", turns)}, true
			}
		case "text":
			if text := strings.TrimSpace(e.Part.Text); text != "" {
				return []string{text}, true
			}
		case "tool_use":
			if e.Part.Type != "tool" {
				return nil, true
			}
			switch e.Part.State.Status {
			case "completed":
				return []string{ActionPrefix + openCodeAction(e.Part.Tool, e.Part.State.Input, cwd)}, true
			case "error":
				msg := firstLine(e.Part.State.Error, 200)
				if msg == "" {
					msg = e.Part.Tool
				}
				return []string{ActionPrefix + openCodeAction(e.Part.Tool, e.Part.State.Input, cwd), "  failed: " + msg}, true
			}
		case "error":
			msg := openCodeError(e.Error)
			if msg == "" {
				msg = "unknown error"
			}
			return []string{"Stopped: " + firstLine(msg, 200)}, true
		case "retry":
			if msg := openCodeError(e.Error); msg != "" {
				return []string{"Retrying: " + firstLine(msg, 200)}, true
			}
		}
		return nil, true
	})
	return usage, err
}

func openCodeError(raw any) string {
	switch value := raw.(type) {
	case string:
		return value
	case map[string]any:
		if data, ok := value["data"].(map[string]any); ok {
			if message, ok := data["message"].(string); ok && message != "" {
				return message
			}
		}
		if message, ok := value["message"].(string); ok && message != "" {
			return message
		}
	}
	return ""
}

func openCodeAction(tool string, input map[string]any, cwd string) string {
	text := func(keys ...string) string {
		for _, key := range keys {
			if value, ok := input[key].(string); ok && value != "" {
				return value
			}
		}
		return ""
	}
	file := text("filePath", "path")
	switch tool {
	case "bash":
		return "Run " + firstLine(text("command"), 160)
	case "read":
		return "Read " + relative(cwd, file)
	case "edit", "multiedit":
		return "Edit " + relative(cwd, file)
	case "write":
		return "Write " + relative(cwd, file)
	case "patch", "apply_patch":
		if file == "" {
			return "Apply patch"
		}
		return "Edit " + relative(cwd, file)
	case "grep":
		return "Search for " + firstLine(text("pattern"), 120)
	case "glob":
		return "Find " + firstLine(text("pattern")+text("path"), 120)
	case "list", "ls":
		return "List " + relative(cwd, text("path"))
	case "webfetch":
		return "Fetch " + firstLine(text("url"), 120)
	case "websearch":
		return "Search the web for " + firstLine(text("query"), 120)
	case "task":
		return "Start a subagent: " + firstLine(text("description"), 120)
	case "todowrite":
		return "Update the plan"
	}
	return "Use " + tool
}
