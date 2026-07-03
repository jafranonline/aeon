package security

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type Decision int

const (
	Allowed Decision = iota
	Denied
	NeedsApproval
)

func (d Decision) String() string {
	switch d {
	case Allowed:
		return "allowed"
	case Denied:
		return "denied"
	case NeedsApproval:
		return "needs_approval"
	default:
		return "unknown"
	}
}

type Policy struct {
	denyPatterns    []*regexp.Regexp
	approvePatterns []*regexp.Regexp
	allowedPaths    []string
	credPatterns    []*regexp.Regexp
}

func NewPolicy(denyPatterns []string, allowedPaths []string) *Policy {
	p := &Policy{
		allowedPaths: allowedPaths,
	}

	// DENY — irreversible catastrophe. Blocked outright, even after approval.
	defaultDeny := []string{
		// Filesystem wipes
		`rm\s+-[a-z]*r[a-z]*\s+/\s*$`,          // rm -rf /
		`rm\s+-[a-z]*r[a-z]*\s+/\s`,            // rm -rf / <more>
		`rm\s+-[a-z]*r[a-z]*\s+/\*`,            // rm -rf /*
		`rm\s+-[a-z]*r[a-z]*\s+~\s*/?\s*$`,     // rm -rf ~ or ~/
		`rm\s+-[a-z]*r[a-z]*\s+\$HOME\b`,       // rm -rf $HOME
		`rm\s+-[a-z]*r[a-z]*\s+/(Users|home|etc|var|usr|bin|sbin|lib|opt|System|Library|Applications|boot)(/\s|/?\s*$)`,
		`find\s+/\s.*-delete`,                  // find / ... -delete
		// Disk / block devices
		`mkfs\.\w+\s+/dev/`,                    // format a disk
		`dd\s+if=.*of=/dev/`,                   // overwrite a disk
		`>\s*/dev/[sv]d`,                       // redirect into a disk device
		`diskutil\s+(erase|reformat|partitionDisk)`,
		// Machine power state
		`(?:^|[;&|]\s*)(shutdown|reboot|halt|poweroff)\b`,
		// Recursive permission/ownership change from filesystem root
		`chmod\s+-R\s+\S+\s+/\s*$`,
		`chown\s+-R\s+\S+\s+/\s*$`,
		// Fork bomb
		`:\(\)\s*\{\s*:\|:&\s*\}\s*;`,
		// Self-termination — the agent must not kill itself
		`systemctl\s+(stop|kill|disable)\s+aeon`,
		`service\s+aeon\s+stop`,
		`pkill.*aeon`,
		`killall.*aeon`,
		`launchctl\s+(unload|remove|bootout).*aeon`,
	}

	// APPROVE — dangerous but sometimes legitimate. Requires the user to tap
	// Approve/Deny (times out → denied). Recoverable actions live here, not DENY.
	defaultApprove := []string{
		// Privilege escalation
		`(?:^|[;&|]\s*)sudo\s`,
		`(?:^|[;&|]\s*)doas\s`,
		`(?:^|[;&|]\s*)su\s`,
		// Pipe-to-shell
		`(?:curl|wget)\s.*\|\s*(sh|bash|zsh)\b`,
		// Recursive or forced deletion (non-catastrophic paths)
		`\brm\s+-[a-z]*r`,
		`\brm\s+-[a-z]*f`,
		`\bfind\s.*-delete\b`,
		// Process termination
		`\b(kill|pkill|killall)\s`,
		// Service / scheduler modification
		`\b(systemctl|launchctl|service)\s`,
		`\bcrontab\s`,
		// Package install / removal / publish
		`\b(brew|apt|apt-get|dnf|yum|pacman)\s+(install|remove|uninstall|purge)\b`,
		`\bnpm\s+(install|publish|uninstall)\b`,
		`\bpip3?\s+install\b`,
		// Credential / sensitive file access
		`(~|\$HOME|/Users/[^/\s]+)/\.(ssh|aws|gnupg|kube)\b`,
		`\bsecurity\s+(dump-keychain|find-generic-password|find-internet-password)\b`,
		// Shell profile modification
		`>>?\s*(~|\$HOME)?/?\.(zshrc|bashrc|bash_profile|profile|zprofile)\b`,
		// Destructive or publishing git operations
		`\bgit\s+push\b`,
		`\bgit\s+reset\s+--hard\b`,
		`\bgit\s+clean\s+-[a-z]*f`,
		// Remote copy / exfiltration
		`\b(scp|rsync)\s.*\S+:`,
		`(?:^|[;&|]\s*)nc\s`,
		// Permission / ownership changes
		`\bchmod\s`,
		`\bchown\s`,
		// Raw disk writer (non-/dev already denied)
		`\bdd\s`,
		// Writing into system directories
		`>\s*/(etc|usr|System|Library|bin|sbin)/`,
	}

	for _, pat := range append(defaultDeny, denyPatterns...) {
		if re, err := regexp.Compile(pat); err == nil {
			p.denyPatterns = append(p.denyPatterns, re)
		}
	}

	for _, pat := range defaultApprove {
		if re, err := regexp.Compile(pat); err == nil {
			p.approvePatterns = append(p.approvePatterns, re)
		}
	}

	// Credential patterns for scrubbing (output only — does not block execution)
	credentialPatterns := []string{
		// Generic key=value
		`(?i)(api[_-]?key|apikey|api_secret)\s*[:=]\s*['"]?([a-zA-Z0-9_\-]{20,})`,
		`(?i)(token|bearer|auth)\s*[:=]\s*['"]?([a-zA-Z0-9_\-\.]{20,})`,
		`(?i)(password|passwd|pwd)\s*[:=]\s*['"]?(\S{6,})`,
		// Provider-specific
		`sk-ant-[a-zA-Z0-9\-_]{20,}`,            // Anthropic
		`sk-[a-zA-Z0-9]{20,}`,                    // OpenAI
		`ghp_[a-zA-Z0-9]{36}`,                    // GitHub PAT
		`glpat-[a-zA-Z0-9\-]{20,}`,               // GitLab PAT
		`AIza[a-zA-Z0-9_\-]{35}`,                  // Google API key
		`xox[bps]-[a-zA-Z0-9\-]+`,                 // Slack
		`AKIA[0-9A-Z]{16}`,                        // AWS access key ID
		`[0-9]{8,10}:[a-zA-Z0-9_\-]{35}`,          // Telegram bot token
		`sk_live_[a-zA-Z0-9]{24,}`,                // Stripe live key
		// Structured secrets
		`eyJ[a-zA-Z0-9_\-]{10,}\.[a-zA-Z0-9_\-]{10,}\.[a-zA-Z0-9_\-]{10,}`, // JWT
		`-----BEGIN\s+(RSA\s+|EC\s+|OPENSSH\s+)?PRIVATE\s+KEY-----`,          // Private keys
		`(?i)(postgres|mysql|mongodb)://[^\s]+:[^\s]+@`,                       // DB connection strings
		`(?i)aws_secret_access_key\s*[:=]\s*['"]?([a-zA-Z0-9/+=]{40})`,       // AWS secret
	}

	for _, pat := range credentialPatterns {
		if re, err := regexp.Compile(pat); err == nil {
			p.credPatterns = append(p.credPatterns, re)
		}
	}

	return p
}

// CheckCommand evaluates a shell command against security policy.
func (p *Policy) CheckCommand(command string) (Decision, string) {
	cmd := strings.TrimSpace(command)

	// Check deny patterns first
	for _, re := range p.denyPatterns {
		if re.MatchString(cmd) {
			return Denied, fmt.Sprintf("Command blocked (matched: %s)", re.String())
		}
	}

	// Check approval-needed patterns
	for _, re := range p.approvePatterns {
		if re.MatchString(cmd) {
			return NeedsApproval, fmt.Sprintf("Command requires approval (matched: %s)", re.String())
		}
	}

	return Allowed, ""
}

// CheckPath validates that a file path is within allowed boundaries.
func (p *Policy) CheckPath(path string) (Decision, string) {
	if len(p.allowedPaths) == 0 {
		return Allowed, ""
	}

	absPath, err := filepath.Abs(path)
	if err != nil {
		return Denied, fmt.Sprintf("Cannot resolve path: %v", err)
	}

	// Resolve symlinks
	if resolved, err := filepath.EvalSymlinks(absPath); err == nil {
		absPath = resolved
	}

	for _, allowed := range p.allowedPaths {
		expandedAllowed := expandHome(allowed)
		absAllowed, err := filepath.Abs(expandedAllowed)
		if err != nil {
			continue
		}
		if resolved, err := filepath.EvalSymlinks(absAllowed); err == nil {
			absAllowed = resolved
		}
		if strings.HasPrefix(absPath, absAllowed) {
			return Allowed, ""
		}
	}

	return Denied, fmt.Sprintf("Path %s is outside allowed directories", absPath)
}

// ScrubCredentials removes API keys, tokens, and passwords from text.
func (p *Policy) ScrubCredentials(text string) string {
	result := text
	for _, re := range p.credPatterns {
		result = re.ReplaceAllStringFunc(result, func(match string) string {
			return "[REDACTED]"
		})
	}
	return result
}

func expandHome(path string) string {
	if strings.HasPrefix(path, "~") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, path[1:])
		}
	}
	return path
}
