package plugin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/redact"
	"github.com/syhgorath/agatha/internal/security"
	"github.com/syhgorath/agatha/internal/tools/external"
	"github.com/syhgorath/agatha/internal/userconf"
)

const (
	maxOutputBytes = 1 << 20
	maxErrorBytes  = 4096
)

// Tool, bir eklenti aracını ajanın araç sözleşmesine (tools.Tool,
// tools.Assessor) uyarlar.
type Tool struct {
	plugin   *Plugin
	spec     ToolSpec
	root     string // workspace
	redactor *redact.Redactor
	getenv   func(string) (string, bool)
}

// OpenOptions, eklentilerin bir oturum için açılma ayarlarıdır.
type OpenOptions struct {
	Logger   *slog.Logger
	Redactor *redact.Redactor
	// ReadOnly: yalnızca kullanıcının onaysız izin verdiği araçlar açılır.
	ReadOnly bool
	Getenv   func(string) (string, bool) // nil: os.LookupEnv
}

// Open, dir'deki açık eklentilerin root'ta kullanılacak araçlarını döner. Dosyalar
// her oturumda yeniden okunur: çalışan daemon'ı yeniden başlatmak gerekmez.
// Bozuk bir eklenti öbürlerini ve oturumu durdurmaz.
func Open(dir, root string, o OpenOptions) []*Tool {
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	list, err := Load(dir)
	if err != nil {
		o.Logger.Warn("eklentiler okunamadı; bu oturumda kullanılamaz", "err", err)
		return nil
	}
	var tools []*Tool
	for _, p := range list {
		if !p.Enabled || !userconf.InWorkspace(p.Workspaces, root) {
			continue
		}
		if p.Problem != nil {
			o.Logger.Warn("eklenti kullanılamıyor", "eklenti", p.Name, "err", p.Problem)
			continue
		}
		for _, t := range p.tools(root, o) {
			if o.ReadOnly && !t.Allowed() {
				continue
			}
			tools = append(tools, t)
		}
	}
	return tools
}

func (p *Plugin) tools(root string, o OpenOptions) []*Tool {
	if o.Redactor == nil {
		o.Redactor = redact.New()
	}
	if o.Getenv == nil {
		o.Getenv = os.LookupEnv
	}
	var out []*Tool
	for _, s := range p.Manifest.Tools {
		out = append(out, &Tool{plugin: p, spec: s, root: root, redactor: o.Redactor, getenv: o.Getenv})
	}
	return out
}

// Tool, eklentinin adı verilen aracını root workspace'i için döner; yoksa nil.
func (p *Plugin) Tool(name, root string) *Tool {
	if p.Manifest == nil {
		return nil
	}
	for _, t := range p.tools(root, OpenOptions{}) {
		if t.spec.Name == name {
			return t
		}
	}
	return nil
}

// Key, aracın onay kartındaki adıdır (plugin:<eklenti>:<araç>).
func (t *Tool) Key() string { return PermissionKey(t.plugin.Name, t.spec.Name) }

// Allowed, kullanıcının araca onaysız çalışma izni verip vermediğidir.
func (t *Tool) Allowed() bool { return slices.Contains(t.plugin.Allow, t.spec.Name) }

func (t *Tool) Definition() llm.ToolDef {
	return llm.ToolDef{Type: "function", Function: llm.FunctionDef{
		Name:        FuncName(t.plugin.Name, t.spec.Name),
		Description: fmt.Sprintf("[user plugin %q] %s", t.plugin.Name, strings.TrimSpace(t.spec.Description)),
		Parameters:  t.spec.schema(),
	}}
}

func (t *Tool) parse(argsJSON string) (map[string]any, error) {
	args, err := external.ParseArgs(argsJSON)
	if err != nil {
		return nil, err
	}
	return args, t.spec.check(args)
}

func (t *Tool) Assess(argsJSON string) security.Assessment {
	args, err := t.parse(argsJSON)
	if err != nil {
		return security.Assessment{Decision: security.PolicyRequiresApproval, Err: err}
	}
	return external.Assess(t.Key(), fmt.Sprintf("Eklenti aracı %s çalışacak: %s\nArgümanlar:", t.Key(), strings.Join(t.spec.Command, " ")),
		args, t.Allowed(), t.redactor)
}

// Execute, aracın programını çalıştırır. Program eklenti klasöründe çalışır
// (workspace'e konmuş bir dosya onun yerine geçemesin); workspace'in yolu
// AGENTD_WORKSPACE değişkenindedir.
func (t *Tool) Execute(ctx context.Context, argsJSON string) (string, error) {
	args, err := t.parse(argsJSON)
	if err != nil {
		return "", err
	}
	if len(args) == 0 {
		argsJSON = "{}"
	}
	if err := t.spec.runnable(t.plugin.Dir); err != nil {
		return "", fmt.Errorf("%s: %w", t.Key(), err)
	}
	env, _ := userconf.Environ(t.plugin.Env, t.getenv)

	tctx, cancel := context.WithTimeout(ctx, t.spec.timeout())
	defer cancel()
	cmd := exec.CommandContext(tctx, t.spec.Command[0], t.spec.Command[1:]...)
	cmd.Dir = t.plugin.Dir
	cmd.Env = append(env, "AGENTD_WORKSPACE="+t.root)
	cmd.Stdin = strings.NewReader(argsJSON)
	stdout, stderr := &limited{}, &limited{}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	// Kendi süreç grubunda: programın alt süreçleri de onunla biter.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	kill := func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.Cancel = kill
	cmd.WaitDelay = time.Second
	err = cmd.Run()
	if cmd.Process != nil {
		_ = kill()
	}
	switch {
	case ctx.Err() != nil:
		return "", fmt.Errorf("%s: %w", t.Key(), ctx.Err())
	case tctx.Err() != nil && err != nil:
		return "", fmt.Errorf("%s did not finish within %s and was stopped", t.Key(), t.spec.timeout())
	case err != nil && !errors.Is(err, exec.ErrWaitDelay): // ErrWaitDelay: program bitti, çıktısını bir alt süreç açık tutuyordu
		text := fmt.Sprintf("%s failed: %v", t.Key(), err)
		for _, s := range []string{tail(stderr.String()), tail(stdout.String())} {
			if s != "" {
				text += "\n" + s
			}
		}
		return "", errors.New(text)
	}
	if out := strings.TrimRight(stdout.String(), "\n"); out != "" {
		return out, nil
	}
	return "(no output)", nil
}

// limited, çıktının yalnızca başını tutar: sonsuz yazan bir program belleği doldurmasın.
type limited struct {
	buf bytes.Buffer
	cut bool
}

func (l *limited) Write(p []byte) (int, error) {
	if room := maxOutputBytes - l.buf.Len(); room < len(p) {
		l.buf.Write(p[:room])
		l.cut = true
	} else {
		l.buf.Write(p)
	}
	return len(p), nil
}

func (l *limited) String() string {
	s := strings.ToValidUTF8(l.buf.String(), "\uFFFD")
	if l.cut {
		s += "\n[output cut at 1 MiB]"
	}
	return s
}

func tail(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > maxErrorBytes {
		s = "…" + strings.ToValidUTF8(s[len(s)-maxErrorBytes:], "")
	}
	return s
}
