package agent

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/ImJafran/aeon/internal/bus"
)

// fakePathChecker denies any path not under an allowed prefix.
type fakePathChecker struct {
	allowedPrefix string
}

func (f fakePathChecker) CheckPath(path string) (int, string) {
	if strings.HasPrefix(path, f.allowedPrefix) {
		return 0, ""
	}
	return 1, "outside allowed directories"
}

func TestFilterAttachments(t *testing.T) {
	a := &AgentLoop{logger: slog.Default()}

	atts := []bus.Attachment{
		{FilePath: "/home/user/.aeon/workspace/report.pdf"},
		{FilePath: "/home/user/.aeon/config.json"}, // secrets — must be blocked
		{FilePath: "/etc/passwd"},                  // system file — must be blocked
	}

	// No checker configured → pass-through (unchanged behavior).
	if got := a.filterAttachments(atts); len(got) != 3 {
		t.Fatalf("no checker: expected 3 attachments, got %d", len(got))
	}

	a.SetPathChecker(fakePathChecker{allowedPrefix: "/home/user/.aeon/workspace/"})

	got := a.filterAttachments(atts)
	if len(got) != 1 {
		t.Fatalf("with checker: expected 1 allowed attachment, got %d", len(got))
	}
	if got[0].FilePath != "/home/user/.aeon/workspace/report.pdf" {
		t.Errorf("unexpected surviving attachment: %s", got[0].FilePath)
	}
}
