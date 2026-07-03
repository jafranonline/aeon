package providers

import (
	"context"
	"os"
	"os/exec"
	"testing"
	"time"
)

// Live smoke test — hits the real `claude` binary and consumes quota, so it is
// opt-in. Run explicitly:
//   AEON_LIVE_CLI=1 go test ./internal/providers/ -run TestLiveClaudeCLI -v -count=1
func TestLiveClaudeCLI(t *testing.T) {
	if os.Getenv("AEON_LIVE_CLI") == "" {
		t.Skip("set AEON_LIVE_CLI=1 to run the live claude CLI test")
	}
	if _, err := exec.LookPath("claude"); err != nil {
		t.Skip("claude binary not on PATH")
	}

	p := NewClaudeCLI("claude", []string{"--disallowedTools", "*"}, 90*time.Second)

	req := CompletionRequest{
		SystemPrompt: "You are Aeon. Use tools to act. Do not explain, just act.",
		Tools: []ToolDef{{
			Name:        "shell_exec",
			Description: "Execute a shell command and return the output.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command": map[string]any{"type": "string", "description": "The shell command to run"},
				},
				"required": []string{"command"},
			},
		}},
		Messages: []Message{{Role: "user", Content: "List the files in the current directory."}},
	}

	// Simulate the agent loop's two-call pattern on one warm session:
	// call 1 → tool call; append assistant+tool-result; call 2 → final answer
	// (delta-sent). Verifies delta-sending keeps the session coherent.
	ctx := context.Background()

	start := time.Now()
	resp1, err := p.Complete(ctx, req)
	if err != nil {
		t.Fatalf("call 1: %v", err)
	}
	t.Logf("call 1 (tool decision): %.2fs toolcalls=%d usage={in=%d out=%d $%.5f}",
		time.Since(start).Seconds(), len(resp1.ToolCalls),
		resp1.Usage.InputTokens, resp1.Usage.OutputTokens, resp1.Usage.CostUSD)
	if len(resp1.ToolCalls) == 0 {
		t.Fatalf("call 1: expected a tool call, got %q", resp1.Content)
	}
	if resp1.Usage.InputTokens == 0 && resp1.Usage.CostUSD == 0 {
		t.Error("call 1: usage/cost not parsed from CLI envelope (all zero)")
	}

	tc := resp1.ToolCalls[0]
	req.Messages = append(req.Messages,
		Message{Role: "assistant", ToolCalls: []ToolCall{tc}},
		Message{Role: "tool", ToolCallID: tc.ID, Content: "total 8\ndrwxr-xr-x  2 user user 4096 Jan 1 12:00 .\n-rw-r--r--  1 user user  220 Jan 1 12:00 notes.txt"},
	)

	start = time.Now()
	resp2, err := p.Complete(ctx, req)
	if err != nil {
		t.Fatalf("call 2: %v", err)
	}
	t.Logf("call 2 (final, delta): %.2fs toolcalls=%d content=%q", time.Since(start).Seconds(), len(resp2.ToolCalls), resp2.Content)
	if resp2.Content == "" && len(resp2.ToolCalls) == 0 {
		t.Error("call 2: expected a final answer referencing the tool result")
	}
	p.Close()
}
