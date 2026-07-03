package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

const maxOutputLen = 10000
const defaultShellTimeout = 120 * time.Second
const maxShellTimeout = 600 * time.Second

type SecurityChecker interface {
	CheckCommand(command string) (int, string) // 0=allowed, 1=denied, 2=needs_approval
	ScrubCredentials(text string) string
}

// approvedContextKey is used to bypass security checks for user-approved commands.
type approvedContextKey struct{}

// WithApproved returns a context that bypasses security approval checks.
// Only use after the user has explicitly approved the command.
func WithApproved(ctx context.Context) context.Context {
	return context.WithValue(ctx, approvedContextKey{}, true)
}

func isApproved(ctx context.Context) bool {
	v, _ := ctx.Value(approvedContextKey{}).(bool)
	return v
}

type ShellExecTool struct {
	timeout        time.Duration
	security       SecurityChecker
	sandboxProfile string // if set, commands run under `sandbox-exec -f <profile>`
}

func NewShellExec() *ShellExecTool {
	return &ShellExecTool{timeout: defaultShellTimeout}
}

func (t *ShellExecTool) SetSecurity(s SecurityChecker) {
	t.security = s
}

// SetSandboxProfile enables kernel-level confinement: shell commands run wrapped
// in `sandbox-exec -f <profile>`. Empty string disables it.
func (t *ShellExecTool) SetSandboxProfile(profilePath string) {
	t.sandboxProfile = profilePath
}

func (t *ShellExecTool) Name() string        { return "shell_exec" }
func (t *ShellExecTool) Description() string { return "Execute a shell command and return the output." }
func (t *ShellExecTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"command": {
				"type": "string",
				"description": "The shell command to execute"
			},
			"timeout_seconds": {
				"type": "integer",
				"description": "Optional timeout in seconds (default: 120, max: 600)"
			}
		},
		"required": ["command"]
	}`)
}

type shellExecParams struct {
	Command        string `json:"command"`
	TimeoutSeconds int    `json:"timeout_seconds"`
}

func (t *ShellExecTool) Execute(ctx context.Context, params json.RawMessage) (ToolResult, error) {
	var p shellExecParams
	if err := json.Unmarshal(params, &p); err != nil {
		return ToolResult{}, fmt.Errorf("parsing params: %w", err)
	}

	if p.Command == "" {
		return ToolResult{ForLLM: "Error: command is required"}, nil
	}

	// Security check — only block truly catastrophic commands
	if t.security != nil {
		decision, reason := t.security.CheckCommand(p.Command)
		switch decision {
		case 1: // Denied — always blocked
			return ToolResult{ForLLM: fmt.Sprintf("BLOCKED: %s", reason)}, nil
		case 2: // NeedsApproval — skip if user already approved
			if !isApproved(ctx) {
				return ToolResult{
					ForLLM:        fmt.Sprintf("REQUIRES APPROVAL: %s\nCommand: %s", reason, p.Command),
					ForUser:       fmt.Sprintf("⚠️ Command requires approval: %s\nReason: %s", p.Command, reason),
					NeedsApproval: true,
					ApprovalInfo:  fmt.Sprintf("Command: %s\nReason: %s", p.Command, reason),
				}, nil
			}
		}
	}

	timeout := t.timeout
	if p.TimeoutSeconds > 0 {
		timeout = time.Duration(p.TimeoutSeconds) * time.Second
		if timeout > maxShellTimeout {
			timeout = maxShellTimeout
		}
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Wrap in the macOS kernel sandbox when configured — a hard backstop that
	// the string-pattern policy above cannot provide (obfuscated commands, etc.).
	var cmd *exec.Cmd
	if t.sandboxProfile != "" {
		cmd = exec.CommandContext(ctx, "sandbox-exec", "-f", t.sandboxProfile, "sh", "-c", p.Command)
	} else {
		cmd = exec.CommandContext(ctx, "sh", "-c", p.Command)
	}

	// Set process group so we can kill the entire tree
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	// Inherit full environment — the agent needs full system access.
	// Credential scrubbing on output prevents leaking secrets to conversation history.

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()

	// Kill process group on timeout
	if ctx.Err() == context.DeadlineExceeded && cmd.Process != nil {
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}

	output := stdout.String()
	errOutput := stderr.String()

	// Truncate if too long
	if len(output) > maxOutputLen {
		output = output[:maxOutputLen] + "\n... [output truncated]"
	}
	if len(errOutput) > maxOutputLen {
		errOutput = errOutput[:maxOutputLen] + "\n... [stderr truncated]"
	}

	var result strings.Builder
	if output != "" {
		result.WriteString(output)
	}
	if errOutput != "" {
		if result.Len() > 0 {
			result.WriteString("\n")
		}
		result.WriteString("[stderr] " + errOutput)
	}

	exitCode := 0
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			exitCode = exitErr.ExitCode()
		} else if ctx.Err() == context.DeadlineExceeded {
			return ToolResult{
				ForLLM: fmt.Sprintf("Command timed out after %v\n%s", timeout, result.String()),
			}, nil
		} else {
			return ToolResult{ForLLM: fmt.Sprintf("Error: %v\n%s", err, result.String())}, nil
		}
	}

	resultStr := result.String()
	if resultStr == "" {
		resultStr = fmt.Sprintf("Command completed (exit code %d)", exitCode)
	} else if exitCode != 0 {
		resultStr = fmt.Sprintf("Exit code %d:\n%s", exitCode, resultStr)
	}

	return ToolResult{ForLLM: resultStr}, nil
}
