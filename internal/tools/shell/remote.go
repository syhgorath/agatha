package shell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/node"
	"github.com/syhgorath/agatha/internal/pty"
	"github.com/syhgorath/agatha/internal/security"
)

// connectTimeout, ssh bağlantısı ve uzak kabuğun açılması için beklenen süredir.
const connectTimeout = 20 * time.Second

// sshLostCode, bağlantı koptuğunda ssh'ın kendi çıkış kodudur.
const sshLostCode = 255

// RemoteTool, remote_exec aracıdır: komutu kullanıcının tanımladığı bir uzak
// makinede çalıştırır. Yerel dosyalar oraya kopyalanmaz.
//
// Salt okunur komutlar da onay ister: uzak makinede workspace sınırı yoktur ve
// çıktı modele gider.
type RemoteTool struct {
	Nodes  []node.Node
	Policy *security.Engine
	// Output, BashTool.Output ile aynıdır; ilk değer düğümün adıdır.
	Output func(node, text string, done bool)

	mu       sync.Mutex
	sessions map[string]*pty.Session
	closed   bool
}

type remoteArgs struct {
	Node       string `json:"node"`
	Command    string `json:"command"`
	TimeoutSec int    `json:"timeout_sec,omitempty"`
}

func (t *RemoteTool) names() []string {
	var out []string
	for _, n := range t.Nodes {
		out = append(out, n.Name)
	}
	return out
}

func (t *RemoteTool) Definition() llm.ToolDef {
	return llm.ToolDef{
		Type: "function",
		Function: llm.FunctionDef{
			Name: "remote_exec",
			Description: "Run a shell command on one of the user's remote machines over SSH and return its exit code and output. Use it only when the task is about that machine. " +
				"Every command needs the user's approval. The remote machine does not have your workspace files or edits; use bash_exec for the workspace. " +
				"Commands do not get interactive input.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"node":        map[string]any{"type": "string", "enum": t.names(), "description": "Remote machine to run on"},
					"command":     map[string]any{"type": "string", "description": "Shell command to run"},
					"timeout_sec": map[string]any{"type": "integer", "description": fmt.Sprintf("Timeout in seconds (default %d, max %d)", DefaultTimeoutSec, MaxTimeoutSec)},
				},
				"required": []string{"node", "command"},
			},
		},
	}
}

func (t *RemoteTool) parse(argsJSON string) (a remoteArgs, n node.Node, err error) {
	if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
		return a, n, fmt.Errorf("INVALID_ARGS: %w", err)
	}
	if a.Command = strings.TrimSpace(a.Command); a.Command == "" {
		return a, n, errors.New("INVALID_ARGS: command is required")
	}
	if a.TimeoutSec < 0 || a.TimeoutSec > MaxTimeoutSec {
		return a, n, fmt.Errorf("INVALID_ARGS: timeout_sec must be between 1 and %d", MaxTimeoutSec)
	}
	for _, n := range t.Nodes {
		if n.Name == a.Node {
			return a, n, nil
		}
	}
	return a, n, fmt.Errorf("INVALID_ARGS: unknown node %q; available: %s", a.Node, strings.Join(t.names(), ", "))
}

// Assess, komutu izin motorundan geçirir ve onay kartını hazırlar.
func (t *RemoteTool) Assess(argsJSON string) security.Assessment {
	a, n, err := t.parse(argsJSON)
	if err != nil {
		return security.Assessment{Decision: security.PolicyRequiresApproval, Err: err}
	}
	as := security.Assessment{Decision: security.PolicyRequiresApproval, Risk: security.RiskHigh,
		Summary: fmt.Sprintf("remote_exec [%s · %s:%s]: %s", n.Name, n.Host, n.Dir, a.Command), EditValue: a.Command}
	switch t.Policy.Evaluate(a.Command) {
	case security.PolicyBlocked:
		as.Decision = security.PolicyBlocked
	case security.PolicyAllowed:
		as.Risk = security.RiskMedium
	}
	if scope, ok := security.NewCommandScope(a.Command); ok {
		// Oturum izni yalnızca aynı düğümde geçerlidir.
		scope.Argv = append([]string{"@" + n.Name}, scope.Argv...)
		as.Scope = &scope
	} else {
		as.OnceOnly = true
	}
	as.Edit = func(edited string) (string, error) {
		a2 := a
		if a2.Command = strings.TrimSpace(edited); a2.Command == "" {
			return "", errors.New("INVALID_ARGS: edited command is empty")
		}
		b, err := json.Marshal(a2)
		return string(b), err
	}
	return as
}

// Execute, komutu düğümün kalıcı kabuğunda çalıştırır. Kopan bağlantı sonraki
// çağrıda yeniden kurulur; yarım kalan komut kendiliğinden yinelenmez.
func (t *RemoteTool) Execute(ctx context.Context, argsJSON string) (string, error) {
	a, n, err := t.parse(argsJSON)
	if err != nil {
		return "", err
	}
	if t.Policy.Evaluate(a.Command) == security.PolicyBlocked {
		return "", errors.New("PERMISSION_DENIED: blocked by the security policy")
	}
	sess, output, err := t.session(n)
	if err != nil {
		return "", err
	}
	out, err := runCommand(ctx, sess, bashArgs{Command: a.Command, TimeoutSec: a.TimeoutSec}, n.Dir, output)
	var start *pty.StartError
	if errors.As(err, &start) {
		return "", connectError(n, start)
	}
	if strings.HasPrefix(out, fmt.Sprintf("exit_code: %d\n%s", sshLostCode, shellRestarted)) {
		return out, fmt.Errorf("the SSH connection to %s was lost while the command was running; it may or may not have finished. Check its effect before running it again", n.Name)
	}
	return out, err
}

// connectError, ssh'ın iletisini ve bilinen iki durumda kullanıcının ne
// yapacağını söyler.
func connectError(n node.Node, start *pty.StartError) error {
	hint := ""
	switch {
	case strings.Contains(start.Output, "REMOTE HOST IDENTIFICATION HAS CHANGED"):
		hint = " The machine's identity key changed: this can be an attack. The user must check it; do not work around it."
	case strings.Contains(start.Output, "Host key verification failed"), strings.Contains(start.Output, "host key is known"):
		hint = fmt.Sprintf(" The machine is not known yet: the user must connect once with `ssh %s` in a terminal and verify its fingerprint.", n.Host)
	case strings.Contains(start.Output, "Permission denied"):
		hint = " Password login is off: the user must set up an SSH key or ssh-agent for this machine."
	}
	return fmt.Errorf("could not connect to %s; the command did not run: %w.%s", n.Name, start, hint)
}

func (t *RemoteTool) session(n node.Node) (*pty.Session, func(string, bool), error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return nil, nil, pty.ErrClosed
	}
	var output func(string, bool)
	if t.Output != nil {
		output = func(text string, done bool) { t.Output(n.Name, text, done) }
	}
	s := t.sessions[n.Name]
	if s == nil {
		s = pty.New(pty.Options{Command: n.Command(), Env: scrubEnv(os.Environ()), StartTimeout: connectTimeout, OnOutput: live(output)})
		if t.sessions == nil {
			t.sessions = map[string]*pty.Session{}
		}
		t.sessions[n.Name] = s
	}
	return s, output, nil
}

// Close, tüm bağlantıları kapatır.
func (t *RemoteTool) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closed = true
	for _, s := range t.sessions {
		s.Close()
	}
	return nil
}
