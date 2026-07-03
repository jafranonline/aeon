package providers

import (
	"encoding/json"
	"testing"
)

func TestClaudeCLIParseOutput_ToolCall(t *testing.T) {
	p := NewClaudeCLI("claude", nil, 0)

	tests := []struct {
		name     string
		envelope string // raw stdout from `claude -p --output-format json`
		wantTool string
		wantArg  string // expected value of arguments.command
	}{
		{
			name:     "pure json tool call",
			envelope: mustEnvelope(`{"tool":"shell_exec","arguments":{"command":"ls -la"}}`),
			wantTool: "shell_exec",
			wantArg:  "ls -la",
		},
		{
			name:     "fenced json tool call",
			envelope: mustEnvelope("```json\n{\"tool\":\"shell_exec\",\"arguments\":{\"command\":\"whoami\"}}\n```"),
			wantTool: "shell_exec",
			wantArg:  "whoami",
		},
		{
			name:     "prose then json",
			envelope: mustEnvelope("Sure, let me run that.\n{\"tool\":\"shell_exec\",\"arguments\":{\"command\":\"uptime\"}}"),
			wantTool: "shell_exec",
			wantArg:  "uptime",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, err := p.parseOutput([]byte(tt.envelope))
			if err != nil {
				t.Fatalf("parseOutput: %v", err)
			}
			if len(resp.ToolCalls) != 1 {
				t.Fatalf("expected 1 tool call, got %d", len(resp.ToolCalls))
			}
			tc := resp.ToolCalls[0]
			if tc.Name != tt.wantTool {
				t.Errorf("tool name = %q, want %q", tc.Name, tt.wantTool)
			}
			if tc.ID == "" {
				t.Error("tool call ID must be set")
			}
			var args struct {
				Command string `json:"command"`
			}
			if err := json.Unmarshal([]byte(tc.Arguments), &args); err != nil {
				t.Fatalf("arguments not valid JSON: %v (%q)", err, tc.Arguments)
			}
			if args.Command != tt.wantArg {
				t.Errorf("arguments.command = %q, want %q", args.Command, tt.wantArg)
			}
		})
	}
}

func TestClaudeCLIHasModelFlag(t *testing.T) {
	tests := []struct {
		flags []string
		want  bool
	}{
		{nil, false},
		{[]string{"--disallowedTools", "*"}, false},
		{[]string{"--model", "sonnet"}, true},
		{[]string{"-m", "haiku"}, true},
		{[]string{"--model=haiku"}, true},
	}
	for _, tt := range tests {
		if got := hasModelFlag(tt.flags); got != tt.want {
			t.Errorf("hasModelFlag(%v) = %v, want %v", tt.flags, got, tt.want)
		}
	}
}

func TestClaudeCLIParseOutput_PlainText(t *testing.T) {
	p := NewClaudeCLI("claude", nil, 0)
	resp, err := p.parseOutput([]byte(mustEnvelope("Hello, I'm just chatting, no tools here.")))
	if err != nil {
		t.Fatalf("parseOutput: %v", err)
	}
	if len(resp.ToolCalls) != 0 {
		t.Errorf("expected no tool calls for plain text, got %d", len(resp.ToolCalls))
	}
	if resp.Content == "" {
		t.Error("expected text content to be preserved")
	}
}

// mustEnvelope wraps a model text result in the CLI's JSON output envelope.
func mustEnvelope(result string) string {
	b, _ := json.Marshal(claudeCLIResponse{Type: "result", Result: result})
	return string(b)
}
