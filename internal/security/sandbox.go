package security

import (
	"fmt"
	"os/exec"
	"runtime"
	"strings"
)

// SandboxAvailable reports whether kernel-level shell sandboxing can be used on
// this host (macOS Seatbelt via /usr/bin/sandbox-exec).
func SandboxAvailable() bool {
	if runtime.GOOS != "darwin" {
		return false
	}
	_, err := exec.LookPath("sandbox-exec")
	return err == nil
}

// DefaultSandboxProfile returns a macOS Seatbelt (SBPL) profile that confines
// shell commands: writes are restricted to the Aeon workspace and temp dirs, and
// reads of credential stores are denied — enforced by the kernel, so obfuscated
// commands can't bypass it. Reads elsewhere and network access stay allowed so
// ordinary commands keep working (the regex policy still gates exfil/pipe-to-shell).
//
// home must be an absolute path (SBPL does not expand "~"). aeonHome is the
// workspace directory to keep writable (e.g. ~/.aeon).
func DefaultSandboxProfile(home, aeonHome string) string {
	return fmt.Sprintf(`(version 1)

;; Aeon shell sandbox — generated default. Edit to taste; Aeon reloads it on restart.
;; Baseline: permit normal operation, then carve out the dangerous capabilities.
(allow default)

;; --- Filesystem integrity: deny all writes, then re-allow workspace + temp ---
(deny file-write* (subpath "/"))
(allow file-write*
    (subpath "%s")
    (subpath "/tmp")
    (subpath "/private/tmp")
    (subpath "/var/folders")
    (subpath "/private/var/folders")
    (literal "/dev/null")
    (literal "/dev/zero")
    (literal "/dev/dtracehelper")
    (regex #"^/dev/tty")
    (regex #"^/dev/fd/")
    (regex #"^/dev/pty")
    (literal "/dev/ptmx"))

;; --- Secret protection: deny reads of credential stores ---
(deny file-read*
    (subpath "%s/.ssh")
    (subpath "%s/.aws")
    (subpath "%s/.gnupg")
    (subpath "%s/.config/gcloud")
    (subpath "%s/Library/Keychains")
    (literal "%s/.netrc"))
`, aeonHome, home, home, home, home, home, home)
}

// WrapSandbox returns the argv that runs cmd under sandbox-exec with the given
// profile file. Callers should only use it when SandboxAvailable() and a profile
// path is configured.
func WrapSandbox(profilePath, shell, command string) []string {
	return []string{"sandbox-exec", "-f", profilePath, shell, "-c", command}
}

// looksLikeProfile is a cheap sanity check that a file is an SBPL profile.
func looksLikeProfile(contents string) bool {
	return strings.Contains(contents, "(version 1)")
}
