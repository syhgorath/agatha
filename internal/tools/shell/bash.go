// Package shell, kabuk komutlarını kalıcı PTY oturumunda çalıştıran
// bash_exec aracını içerir. Her komut önce internal/security izin motorundan
// geçer.
package shell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/pty"
	"github.com/syhgorath/agatha/internal/security"
	"github.com/syhgorath/agatha/internal/tools/fs"
)

const (
	DefaultTimeoutSec = 30
	MaxTimeoutSec     = 300
)

// secretEnvRe, kabuğa aktarılmayan ortam değişkeni adlarıdır: ajanın
// çalıştırdığı komutlar sağlayıcı anahtarlarını göremez.
var secretEnvRe = regexp.MustCompile(`(?i)(SECRET|TOKEN|PASSWORD|PASSWD|API_?KEY|PRIVATE_KEY|ACCESS_KEY|CREDENTIAL)`)

// highRiskPrefixes, onay kartında HIGH risk olarak işaretlenen komutlardır.
var highRiskPrefixes = []string{"rm", "curl", "wget", "ssh", "scp", "rsync", "git push", "git reset", "git clean", "docker", "chmod", "chown", "kill", "pkill"}

// BashTool, bash_exec aracıdır. Kabuk ilk çalıştırmada başlatılır.
type BashTool struct {
	Root   string
	Policy *security.Engine
	// Output doluysa çalışan komutu ve çıktısını canlı alır; done, komutun
	// bittiğini söyler. Metin redakte edilmemiştir.
	Output func(text string, done bool)
	// Jobs doluysa model komutu arka planda başlatabilir (background).
	Jobs *Jobs

	mu      sync.Mutex
	session *pty.Session
	closed  bool
}

// New, workspaceRoot'a bağlı bir bash_exec aracı döner.
func New(workspaceRoot string) *BashTool {
	return &BashTool{Root: workspaceRoot, Policy: security.NewEngine()}
}

type bashArgs struct {
	Command    string `json:"command"`
	TimeoutSec int    `json:"timeout_sec,omitempty"`
	Workdir    string `json:"workdir,omitempty"`
	Background bool   `json:"background,omitempty"`
}

func (t *BashTool) Definition() llm.ToolDef {
	def := llm.ToolDef{
		Type: "function",
		Function: llm.FunctionDef{
			Name: "bash_exec",
			Description: "Run a shell command in the workspace and return its exit code and output. " +
				"Read-only commands (ls, cat, grep, git status, ...) run immediately; anything that changes the system needs the user's approval. " +
				"Commands do not get interactive input. Environment variables persist between calls; the working directory is reset to the workspace (or workdir) every time. " +
				"Do not call exit: it ends the shell session and resets the environment.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command":     map[string]any{"type": "string", "description": "Shell command to run"},
					"timeout_sec": map[string]any{"type": "integer", "description": fmt.Sprintf("Timeout in seconds (default %d, max %d)", DefaultTimeoutSec, MaxTimeoutSec)},
					"workdir":     map[string]any{"type": "string", "description": "Optional directory to run in, as a path relative to the workspace root (for example \"internal/api\"). Leave it out to run in the workspace root."},
				},
				"required": []string{"command"},
			},
		},
	}
	if t.Jobs != nil {
		def.Function.Parameters.(map[string]any)["properties"].(map[string]any)["background"] = map[string]any{"type": "boolean",
			"description": "true: start a command that does not end by itself (dev server, watcher) and continue without waiting; use this instead of & or nohup. Read or stop it with background_job. Do not use it for tests or builds."}
	}
	return def
}

// workdirHint, geçersiz workdir hatasında modele nasıl düzelteceğini söyler.
const workdirHint = `workdir is a directory path relative to the workspace root, such as "internal/api"; leave workdir out to run in the workspace root.`

func (t *BashTool) parse(argsJSON string) (bashArgs, string, error) {
	var a bashArgs
	if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
		return a, "", fmt.Errorf("INVALID_ARGS: %w", err)
	}
	a.Command = strings.TrimSpace(a.Command)
	if a.Command == "" {
		return a, "", fmt.Errorf("INVALID_ARGS: command is required")
	}
	if a.TimeoutSec < 0 || a.TimeoutSec > MaxTimeoutSec {
		return a, "", fmt.Errorf("INVALID_ARGS: timeout_sec must be between 1 and %d", MaxTimeoutSec)
	}
	if a.Background && t.Jobs == nil {
		return a, "", fmt.Errorf("INVALID_ARGS: background commands are not available in this session")
	}
	if a.Background {
		a.Command = trimAmpersand(a.Command)
	}
	wd := a.Workdir
	if wd == "" {
		wd = "."
	}
	dir, err := fs.ResolveInRoot(t.Root, wd)
	if errors.Is(err, fs.ErrNotFound) {
		// Gerçek denemede qwen3:8b "workspace root" ifadesini klasör adı sanıp
		// workdir'e "workspace-root" yazdı ve aynı hatayı üç kez tekrarladı.
		return a, "", fmt.Errorf("%w (workdir). %s", err, workdirHint)
	}
	if err != nil {
		return a, "", err
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return a, "", fmt.Errorf("INVALID_ARGS: workdir %q is not a directory. %s", wd, workdirHint)
	}
	return a, dir, nil
}

// Assess, komutu izin motorundan geçirir ve onay kartını hazırlar.
func (t *BashTool) Assess(argsJSON string) security.Assessment {
	a, _, err := t.parse(argsJSON)
	if err != nil {
		return security.Assessment{Decision: security.PolicyRequiresApproval, Err: err}
	}

	// Yalnızca modelin isteği geri çevrilir; kullanıcı kartta böyle bir komut
	// yazdıysa çalışır.
	if a.Background && detached.MatchString(quoted.ReplaceAllString(a.Command, "x")) {
		return security.Assessment{Decision: security.PolicyRequiresApproval, Err: errMixedJob}
	}

	decision := t.Policy.Evaluate(a.Command)
	summary := "bash_exec: " + a.Command
	if a.Workdir != "" && a.Workdir != "." {
		summary += "   (dizin: " + a.Workdir + ")"
	}
	if a.Background {
		summary += "   (arka planda)"
	}
	if decision == security.PolicyAllowed && touchesOutside(a.Command) {
		// Salt okunur bir komut bile workspace dışını okumamalı (ör. cat ~/.aws/credentials).
		decision = security.PolicyRequiresApproval
		summary += "   [workspace dışı yol]"
	}

	as := security.Assessment{Decision: decision, Summary: summary, EditValue: a.Command}
	switch {
	case decision == security.PolicyBlocked:
		as.Risk = security.RiskHigh
	case decision == security.PolicyAllowed:
		as.Risk = security.RiskLow
	case isHighRisk(a.Command):
		as.Risk = security.RiskHigh
	default:
		as.Risk = security.RiskMedium
	}
	if scope, ok := security.NewCommandScope(a.Command); ok {
		as.Scope = &scope
	} else {
		as.OnceOnly = true
	}
	// Arka planda başlatılan bir testin sonucu bu çağrıda görülmez.
	if check, ok := security.NewTestCheck(a.Command, a.Workdir); ok && !a.Background {
		check.MarkMissingTarget(t.Root)
		as.Check = &check
	}
	as.Edit = func(edited string) (string, error) {
		edited = strings.TrimSpace(edited)
		if edited == "" {
			return "", fmt.Errorf("INVALID_ARGS: edited command is empty")
		}
		a2 := a
		a2.Command = edited
		b, err := json.Marshal(a2)
		return string(b), err
	}
	return as
}

// Execute, komutu çalıştırır. Sıfırdan farklı çıkış kodunda çıktıyla birlikte
// hata da döner; böylece motor aynı adımdaki bağımlı değişiklikleri iptal eder.
func (t *BashTool) Execute(ctx context.Context, argsJSON string) (string, error) {
	a, dir, err := t.parse(argsJSON)
	if err != nil {
		return "", err
	}
	// Derinlemesine savunma: motor engelli bir komutu buraya göndermemeli.
	if t.Policy.Evaluate(a.Command) == security.PolicyBlocked {
		return "", fmt.Errorf("PERMISSION_DENIED: blocked by the security policy")
	}

	var out string
	if a.Background {
		out, err = t.Jobs.start(ctx, a.Command, dir)
	} else {
		sess, serr := t.shell()
		if serr != nil {
			return "", serr
		}
		out, err = runCommand(ctx, sess, a, dir, t.Output)
		if errors.Is(err, errTimedOut) && t.Jobs != nil {
			out += backgroundHint
		}
	}
	if out == "" { // komut hiç çalışmadı
		return out, err
	}
	out = addLine(out, missingPython(a.Command, out))
	if t.Jobs != nil {
		if !a.Background {
			if wrong := t.Jobs.wrongPort(a.Command); wrong != nil {
				err = errors.Join(err, wrong)
			}
		}
		out = addLine(out, t.Jobs.news(err != nil)+t.Jobs.opened())
	}
	return out, err
}

// addLine, line doluysa onu çıktının altına ayrı satır olarak ekler.
func addLine(out, line string) string {
	if line != "" && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	return out + line
}

// trimAmpersand, arka planda başlatılan komutun sonundaki "&"i atar: onunla
// kabuk hemen biter, iş bitmiş sayılır ve asıl süreç kapatılırdı. Gerçek
// denemede qwen3:8b ikisini birlikte kullandı.
func trimAmpersand(command string) string {
	c, ok := strings.CutSuffix(command, "&")
	if c = strings.TrimRight(c, " \t"); !ok || c == "" || strings.HasSuffix(c, "&") || strings.HasSuffix(c, `\`) {
		return command
	}
	return c
}

// detached, komutun içinde tek başına duran "&"dir ("&&", "2>&1", "&>" değil).
var (
	detached = regexp.MustCompile(`[^&>\\]&([^&>]|$)`)
	quoted   = regexp.MustCompile(`'[^']*'|"(\\.|[^"\\])*"`)
)

// errMixedJob, "sunucu & sleep 20 && curl" gibi bir arka plan işini hiç
// başlatmadan geri çevirir. Gerçek denemede qwen3:14b böyle bir işi başlatıp
// sonucu beklemeden cevap verdi; iş oturumla kapandı, curl hiç çalışmadı.
// Başladıktan sonra uyarmak yetmedi: model ya yine bekledi ya da ikinci
// sunucuyu aynı portta açmaya çalıştı.
var errMixedJob = errors.New("INVALID_ARGS: nothing was started, because a background job must be a single command and this one runs several with &. " +
	"Start the server alone with background: true, then run each of the other commands in its own bash_exec call")

// noPython, bu makinede olmayan "python" ya da "pip" için kabuğun hatasıdır.
// Çıktısı /dev/null'a giden komutta hata görünmez; o zaman 127 çıkış koduna ve
// komuttaki ada (runsPython) bakılır.
var (
	noPython   = regexp.MustCompile(`(?m)(?:^|: )(python|pip): command not found\r?$`)
	runsPython = regexp.MustCompile(`(?:^|[\s;&|(])(python|pip)(?:\s|$)`)
)

// missingPython, yalnızca python3 kurulu makinede (ör. macOS) modele doğru adı
// söyler. Gerçek denemede qwen3:14b "python" bulunamayınca çoğu kez Python
// kurulu değil deyip işi bıraktı.
func missingPython(command, out string) string {
	m := noPython.FindStringSubmatch(out)
	if m == nil && strings.HasPrefix(out, "exit_code: 127\n") {
		m = runsPython.FindStringSubmatch(command)
	}
	if m == nil {
		return ""
	}
	if _, err := exec.LookPath(m[1]); err == nil {
		return "" // eksik olan başka bir komut
	}
	if _, err := exec.LookPath(m[1] + "3"); err != nil {
		return ""
	}
	return fmt.Sprintf("HINT: this machine has no `%[1]s` command, but `%[1]s3` is installed. Run the same command with `%[1]s3`.\n", m[1])
}

const backgroundHint = "\nHINT: if this command never ends by itself (a server, a watcher), run it with background: true.\n"

var errTimedOut = errors.New("command timed out")

const shellRestarted = "(kabuk sonlandı ve yeniden başlatılacak; ortam değişkenleri sıfırlandı)\n"

// runCommand, komutu oturumda çalıştırır ve modele dönecek metni kurar.
func runCommand(ctx context.Context, sess *pty.Session, a bashArgs, dir string, output func(text string, done bool)) (string, error) {
	timeout := a.TimeoutSec
	if timeout == 0 {
		timeout = DefaultTimeoutSec
	}
	if output != nil {
		output("$ "+a.Command+"\n", false)
	}
	res, err := sess.Run(ctx, a.Command, dir, time.Duration(timeout)*time.Second)
	if output != nil {
		end := fmt.Sprintf("[çıkış kodu %d]", res.ExitCode)
		if res.TimedOut {
			end = "[kesildi]"
		}
		output("", true)
		output(end, true)
	}
	if err != nil {
		return "", err
	}

	var b strings.Builder
	fmt.Fprintf(&b, "exit_code: %d\n", res.ExitCode)
	switch {
	case res.TimedOut:
		fmt.Fprintf(&b, "(komut %d sn sonra zaman aşımıyla kesildi)\n", timeout)
	case res.Restarted:
		b.WriteString(shellRestarted)
	}
	// Modele gidecek kırpma motorda yapılır (memory.Truncator); burada tam
	// çıktı döner ki kırpılan kısım log dosyasına eksiksiz yazılabilsin.
	b.WriteString(res.Output)
	if res.ExitCode != 0 && wrongGoTarget.MatchString(res.Output) {
		b.WriteString(wrongGoTargetHint)
	}

	switch {
	case res.TimedOut:
		return b.String(), fmt.Errorf("%w after %ds", errTimedOut, timeout)
	case res.ExitCode != 0:
		return b.String(), fmt.Errorf("command exited with code %d", res.ExitCode)
	}
	return b.String(), nil
}

// wrongGoTarget, "go test"in verilen paketi hiç bulamadığı çıktıdır. Gerçek
// denemede qwen3:8b "go test ./sira"yı sira klasöründe çalıştırdı ve bunu
// bozuk proje ya da eksik go.mod sanıp yanlış rapor verdi.
var wrongGoTarget = regexp.MustCompile(`(?m)^(stat .*: directory not found|package \S+ is not in std .*)\r?$`)

const wrongGoTargetHint = "HINT: no test ran, because the package argument is wrong; the project itself may be fine. Packages are relative to workdir: " +
	"use `go test .` for the package in workdir, or leave workdir out and use `go test ./...`.\n"

func (t *BashTool) shell() (*pty.Session, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return nil, pty.ErrClosed
	}
	if t.session == nil {
		opts := pty.Options{Env: guardGit(scrubEnv(os.Environ())), OnOutput: live(t.Output)}
		s, err := pty.Start(opts)
		if err != nil {
			return nil, err
		}
		t.session = s
	}
	return t.session, nil
}

// live, canlı çıktı alıcısını oturumun biçimine çevirir.
func live(output func(text string, done bool)) func(string) {
	if output == nil {
		return nil
	}
	return func(text string) { output(text, false) }
}

// Close, kabuk oturumunu sonlandırır.
func (t *BashTool) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closed = true
	if t.session != nil {
		return t.session.Close()
	}
	return nil
}

// guardGit, git'in ".git" adını taşımayan klasörleri kendiliğinden depo
// saymasını kapatır (safe.bareRepository, git 2.38+). Alt ajan kendi
// kopyasında onaysız dosya oluşturabilir; HEAD, config, objects ve refs
// içeren sahte bir depoda onaysız çalışan "git status" bile config'teki
// core.fsmonitor komutunu çalıştırırdı.
func guardGit(env []string) []string {
	n := 0
	out := env[:0:0]
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "GIT_CONFIG_COUNT="); ok {
			n, _ = strconv.Atoi(v) // kullanıcının kendi ayarları korunur
			continue
		}
		out = append(out, kv)
	}
	return append(out, fmt.Sprintf("GIT_CONFIG_COUNT=%d", n+1),
		fmt.Sprintf("GIT_CONFIG_KEY_%d=safe.bareRepository", n), fmt.Sprintf("GIT_CONFIG_VALUE_%d=explicit", n))
}

func scrubEnv(env []string) []string {
	out := env[:0:0]
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if !secretEnvRe.MatchString(name) {
			out = append(out, kv)
		}
	}
	return out
}

// touchesOutside, komutun workspace dışına işaret eden bir yol argümanı
// içerip içermediğini kaba biçimde söyler (mutlak yol, ~, ..).
func touchesOutside(command string) bool {
	fields := strings.Fields(command)
	for _, f := range fields[1:] {
		if _, v, ok := strings.Cut(f, "="); ok && strings.HasPrefix(f, "-") {
			f = v
		}
		if strings.HasPrefix(f, "/") || strings.HasPrefix(f, "~") || f == ".." ||
			strings.HasPrefix(f, "../") || strings.Contains(f, "/../") || strings.HasSuffix(f, "/..") {
			return true
		}
	}
	return false
}

func isHighRisk(command string) bool {
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return false
	}
	fields[0] = filepath.Base(fields[0])
	for _, p := range highRiskPrefixes {
		pf := strings.Fields(p)
		if len(fields) >= len(pf) && strings.Join(fields[:len(pf)], " ") == p {
			return true
		}
	}
	return strings.ContainsAny(command, "|;&")
}
