package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ImJafran/aeon/internal/security"
)

// TestShellSandboxConfinement verifies the macOS Seatbelt profile actually blocks
// writes outside the workspace at the kernel level, while normal commands work.
func TestShellSandboxConfinement(t *testing.T) {
	if runtime.GOOS != "darwin" || !security.SandboxAvailable() {
		t.Skip("sandbox-exec not available on this host")
	}

	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	workspace := filepath.Join(t.TempDir(), "aeon-ws")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	profilePath := filepath.Join(t.TempDir(), "sandbox.sb")
	if err := os.WriteFile(profilePath, []byte(security.DefaultSandboxProfile(home, workspace)), 0o644); err != nil {
		t.Fatal(err)
	}

	tool := NewShellExec()
	tool.SetSandboxProfile(profilePath)

	run := func(cmd string) string {
		params, _ := json.Marshal(map[string]string{"command": cmd})
		res, err := tool.Execute(context.Background(), params)
		if err != nil {
			t.Fatalf("Execute(%q): %v", cmd, err)
		}
		return res.ForLLM
	}

	homeProbe := filepath.Join(home, ".aeon_sandbox_probe_delete_me")
	defer os.Remove(homeProbe)

	tests := []struct {
		name       string
		cmd        string
		wantBlocked bool
	}{
		{"normal echo works", "echo sandbox-ok", false},
		{"write to workspace allowed", "echo x > " + filepath.Join(workspace, "f.txt"), false},
		{"write to /tmp allowed", "echo x > /tmp/aeon_sbtest_tmp.txt", false},
		{"read /etc/hosts allowed", "cat /etc/hosts", false},
		{"write to HOME blocked", "echo x > " + homeProbe, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := run(tt.cmd)
			blocked := strings.Contains(out, "not permitted") || strings.Contains(out, "Operation not permitted")
			if blocked != tt.wantBlocked {
				t.Errorf("cmd %q: blocked=%v want=%v (output: %q)", tt.cmd, blocked, tt.wantBlocked, out)
			}
		})
	}

	// Belt-and-suspenders: the HOME probe file must not exist.
	if _, err := os.Stat(homeProbe); err == nil {
		t.Errorf("sandbox failed: %s was written despite confinement", homeProbe)
	}
}
