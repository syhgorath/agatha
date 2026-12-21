// Package security, komut risk sınıflandırmasını (izin motoru) ve onay
// akışının sözleşmesini içerir.
package security

import (
	"path/filepath"
	"regexp"
	"strings"
)

type PolicyDecision int

const (
	PolicyAllowed          PolicyDecision = iota // Read-Only: onaysız çalışır
	PolicyRequiresApproval                       // Mutating veya bilinmeyen: WAITING_APPROVAL
	PolicyBlocked                                // Denylist: otomatik reddedilir
)

// shellMetaChars içeren bir komut asla otomatik izin almaz.
const shellMetaChars = ";&|<>$`()\\'\"\n"

type Engine struct {
	allowlist   [][]string          // argv önekleri, örn. {"git", "status"}
	unsafeFlags map[string][]string // allowlist komutunu Mutating'e çeviren bayraklar
	denylist    []*regexp.Regexp
}

func NewEngine() *Engine {
	return &Engine{
		allowlist: splitAll([]string{
			"ls", "cat", "head", "tail", "find", "grep", "rg", "wc", "file", "stat",
			"pwd", "whoami", "uname", "df", "free", "ps",
			"git status", "git log", "git diff", "git branch", "git show",
		}),
		unsafeFlags: map[string][]string{
			"find":       {"-exec", "-execdir", "-ok", "-okdir", "-delete", "-fprint", "-fprint0", "-fprintf", "-fls"},
			"git branch": {"-d", "-D", "-m", "-M", "-c", "-C", "-f", "-u", "--delete", "--move", "--copy", "--force", "--set-upstream-to", "--unset-upstream", "--edit-description"},
			"git diff":   {"--output", "--ext-diff"},
			"git log":    {"--output"},
			"git show":   {"--output"},
			"tail":       {"-f", "-F", "--follow"},
		},
		denylist: compileAll([]string{
			`\brm\s+(-[a-zA-Z]*\s+)*(/|~|\*)(\s|$)`, // rm -rf /, rm -r -f ~, rm -fr *
			`--no-preserve-root`,
			`\bmkfs(\.\w+)?\b`,
			`\bdd\s+if=`,
			`\b(sudo|su|doas)\b`,
			`\bchown\s+root\b`,
			`>\s*/dev/sd`,
			`\b(shutdown|reboot|halt|poweroff)\b`,
		}),
	}
}

func (e *Engine) Evaluate(command string) PolicyDecision {
	cmd := strings.TrimSpace(command)
	if cmd == "" {
		return PolicyBlocked
	}

	for _, re := range e.denylist {
		if re.MatchString(cmd) {
			return PolicyBlocked
		}
	}

	if strings.ContainsAny(cmd, shellMetaChars) {
		return PolicyRequiresApproval
	}

	argv := strings.Fields(cmd)
	argv[0] = filepath.Base(argv[0])

	for _, prefix := range e.allowlist {
		if !hasPrefix(argv, prefix) {
			continue
		}
		if e.hasUnsafeFlag(strings.Join(prefix, " "), argv[len(prefix):]) {
			return PolicyRequiresApproval
		}
		return PolicyAllowed
	}

	return PolicyRequiresApproval
}

func (e *Engine) hasUnsafeFlag(cmd string, args []string) bool {
	for _, arg := range args {
		for _, flag := range e.unsafeFlags[cmd] {
			if arg == flag || strings.HasPrefix(arg, flag+"=") {
				return true
			}
			// Birleşik kısa bayraklar: "-vD" içindeki "-D", "-fn" içindeki "-f".
			if len(flag) == 2 && strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") &&
				strings.ContainsRune(arg[1:], rune(flag[1])) {
				return true
			}
		}
	}
	return false
}

func hasPrefix(argv, prefix []string) bool {
	if len(argv) < len(prefix) {
		return false
	}
	for i := range prefix {
		if argv[i] != prefix[i] {
			return false
		}
	}
	return true
}

func splitAll(cmds []string) [][]string {
	out := make([][]string, len(cmds))
	for i, c := range cmds {
		out[i] = strings.Fields(c)
	}
	return out
}

func compileAll(patterns []string) []*regexp.Regexp {
	out := make([]*regexp.Regexp, len(patterns))
	for i, p := range patterns {
		out[i] = regexp.MustCompile(p)
	}
	return out
}
