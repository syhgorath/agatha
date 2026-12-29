package shell

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/syhgorath/agatha/internal/security"
)

// Bu dosyadaki testler gerçek bir kabuk çalıştırır. Yıkıcı kalıplar
// (rm -rf /, rm -rf ~ ...) yalnızca hiçbir şey çalıştırmayan Assess
// testlerinde kullanılır; Execute testleri savunma bozulsa bile zararsız
// komutlarla yazılmıştır.

func args(cmd string, extra ...any) string {
	m := map[string]any{"command": cmd}
	for i := 0; i+1 < len(extra); i += 2 {
		m[extra[i].(string)] = extra[i+1]
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func TestAssess(t *testing.T) {
	root := t.TempDir()
	os.Mkdir(filepath.Join(root, "sub"), 0o755)
	os.WriteFile(filepath.Join(root, "notes.txt"), []byte("x"), 0o644)
	tool := New(root)

	cases := []struct {
		name     string
		args     string
		decision security.PolicyDecision
		risk     security.Risk
		onceOnly bool
		errText  string
	}{
		{"read-only", args("ls -la"), security.PolicyAllowed, security.RiskLow, false, ""},
		{"git status", args("git status"), security.PolicyAllowed, security.RiskLow, false, ""},
		{"go test needs approval", args("go test ./..."), security.PolicyRequiresApproval, security.RiskMedium, false, ""},
		{"rm is high risk", args("rm notes.txt"), security.PolicyRequiresApproval, security.RiskHigh, false, ""},
		{"pipeline: once only", args("cat a | wc -l"), security.PolicyRequiresApproval, security.RiskHigh, true, ""},
		{"absolute path read", args("cat /etc/passwd"), security.PolicyRequiresApproval, security.RiskMedium, false, ""},
		{"home read", args("cat ~/.aws/credentials"), security.PolicyRequiresApproval, security.RiskMedium, false, ""},
		{"parent read", args("ls ../"), security.PolicyRequiresApproval, security.RiskMedium, false, ""},
		{"flag with outside path", args("grep --file=/etc/hosts x"), security.PolicyRequiresApproval, security.RiskMedium, false, ""},
		{"denylist root", args("rm -rf /"), security.PolicyBlocked, security.RiskHigh, false, ""},
		{"denylist home", args("rm -rf ~"), security.PolicyBlocked, security.RiskHigh, false, ""},
		{"sudo", args("sudo ls"), security.PolicyBlocked, security.RiskHigh, false, ""},
		{"workdir", args("ls", "workdir", "sub"), security.PolicyAllowed, security.RiskLow, false, ""},
		{"empty", args("  "), 0, "", false, "command is required"},
		{"bad timeout", args("ls", "timeout_sec", 999), 0, "", false, "timeout_sec"},
		{"workdir escape", args("ls", "workdir", ".."), 0, "", false, "PERMISSION_DENIED"},
		{"workdir missing", args("ls", "workdir", "nope"), 0, "", false, "NOT_FOUND"},
		// Gerçek denemede model "workspace root" ifadesini klasör adı sandı.
		{"workdir hint", args("ls", "workdir", "workspace-root"), 0, "", false, "leave workdir out to run in the workspace root"},
		{"workdir is a file", args("ls", "workdir", "notes.txt"), 0, "", false, "is not a directory. workdir is a directory path"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := tool.Assess(c.args)
			if c.errText != "" {
				if a.Err == nil || !strings.Contains(a.Err.Error(), c.errText) {
					t.Fatalf("err = %v, want %q", a.Err, c.errText)
				}
				return
			}
			if a.Err != nil || a.Decision != c.decision || a.Risk != c.risk || a.OnceOnly != c.onceOnly {
				t.Fatalf("assess = {decision:%v risk:%v once:%v err:%v}", a.Decision, a.Risk, a.OnceOnly, a.Err)
			}
			if !c.onceOnly && a.Scope == nil {
				t.Fatal("missing session scope")
			}
		})
	}
}

func TestAssessEdit(t *testing.T) {
	tool := New(t.TempDir())
	a := tool.Assess(args("go test ./...", "timeout_sec", 60))
	if a.EditValue != "go test ./..." || a.Edit == nil {
		t.Fatalf("assess = %+v", a)
	}
	edited, err := a.Edit("  go test -run TestX ./calc ")
	if err != nil {
		t.Fatal(err)
	}
	var got bashArgs
	json.Unmarshal([]byte(edited), &got)
	if got.Command != "go test -run TestX ./calc" || got.TimeoutSec != 60 {
		t.Fatalf("edited args = %s", edited)
	}
	if _, err := a.Edit("   "); err == nil {
		t.Fatal("empty edit should fail")
	}
}

func newTestTool(t *testing.T) (*BashTool, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir()) // kabuk gerçek ev dizinini görmesin
	root := t.TempDir()
	tool := New(root)
	t.Cleanup(func() { tool.Close() })
	return tool, root
}

func TestExecute(t *testing.T) {
	tool, root := newTestTool(t)
	os.WriteFile(filepath.Join(root, "a.txt"), []byte("hello\n"), 0o644)
	os.Mkdir(filepath.Join(root, "sub"), 0o755)
	t.Setenv("AGENT_TEST_API_KEY", "should-not-leak")
	t.Setenv("AGENT_TEST_PLAIN", "visible")
	ctx := context.Background()

	out, err := tool.Execute(ctx, args("cat a.txt"))
	if err != nil || out != "exit_code: 0\nhello\n" {
		t.Fatalf("out=%q err=%v", out, err)
	}

	out, err = tool.Execute(ctx, args("pwd", "workdir", "sub"))
	if err != nil || !strings.HasSuffix(strings.TrimSpace(out), "/sub") {
		t.Fatalf("workdir: out=%q err=%v", out, err)
	}

	out, err = tool.Execute(ctx, args("echo oops >&2; exit 3"))
	// "exit" kabuğu sonlandırır: çıkış kodu korunur, model ortamın sıfırlandığını öğrenir.
	if err == nil || !strings.Contains(err.Error(), "code 3") || !strings.HasPrefix(out, "exit_code: 3\n") ||
		!strings.Contains(out, "yeniden başlatılacak") || !strings.HasSuffix(out, "oops\n") {
		t.Fatalf("nonzero exit: out=%q err=%v", out, err)
	}

	out, err = tool.Execute(ctx, args("sleep 5", "timeout_sec", 1))
	if err == nil || !strings.Contains(out, "zaman aşımıyla kesildi") {
		t.Fatalf("timeout: out=%q err=%v", out, err)
	}

	// Sırlar kabuğa aktarılmaz, diğer ortam değişkenleri aktarılır.
	out, _ = tool.Execute(ctx, args("echo key=${AGENT_TEST_API_KEY:-none} plain=$AGENT_TEST_PLAIN"))
	if !strings.Contains(out, "key=none plain=visible") {
		t.Fatalf("env: %q", out)
	}
}

// Derinlemesine savunma: denylist'e takılan bir komut Execute'a gelse bile
// çalışmaz. "sudo -n true" denylist'e takılır ama savunma bozulsa bile
// zararsızdır (parola sormaz, hiçbir şey yapmaz).
func TestExecuteRefusesBlockedCommand(t *testing.T) {
	tool, _ := newTestTool(t)
	if tool.Policy.Evaluate("sudo -n true") != security.PolicyBlocked {
		t.Fatal("test precondition: command must be on the denylist")
	}
	out, err := tool.Execute(context.Background(), args("sudo -n true"))
	if err == nil || !strings.Contains(err.Error(), "PERMISSION_DENIED") || out != "" {
		t.Fatalf("blocked command executed: out=%q err=%v", out, err)
	}
	if tool.session != nil {
		t.Fatal("shell must not even be started for a blocked command")
	}
}

// Kabuk aracı tam çıktıyı döner: modele gidecek kırpma motorda yapılır ve
// kırpılan kısım log dosyasına eksiksiz yazılır. (Önceden burada ortası atılan
// 16 KB'lık bir kesme vardı; tam log eksik kalırdı.)
func TestExecuteReturnsFullOutput(t *testing.T) {
	tool, _ := newTestTool(t)
	out, err := tool.Execute(context.Background(), args("seq 1 20000"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "\n10000\n") || !strings.HasSuffix(out, "20000\n") {
		t.Fatalf("output not complete: len=%d", len(out))
	}
}

func TestCloseStopsShell(t *testing.T) {
	tool, _ := newTestTool(t)
	tool.Execute(context.Background(), args("true"))
	tool.Close()
	if _, err := tool.Execute(context.Background(), args("true")); err == nil {
		t.Fatal("expected error after Close")
	}
}

// Var olmayan bir pakete yapılan "go test" düşen bir test değildir: sonradan
// geçen gerçek koşu onu kapatır. Gerçekten düşen testler kapanmaz.
func TestMissingTestTargetIsCoveredByARealRun(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "tarih"), 0o755)
	os.MkdirAll(filepath.Join(root, "fiyat"), 0o755)
	tool := New(root)
	check := func(command, workdir string) security.TestCheck {
		t.Helper()
		as := tool.Assess(fmt.Sprintf(`{"command":%q,"workdir":%q}`, command, workdir))
		if as.Err != nil || as.Check == nil {
			t.Fatalf("%s: %+v", command, as)
		}
		return *as.Check
	}
	pass := check("go test ./tarih", ".")
	for _, c := range []struct {
		command, workdir string
		covered          bool
	}{
		{"go test ./tarih", "tarih", true}, {"go test ./yok/...", ".", true},
		{"go test ./fiyat", ".", false}, {"go test ./...", "tarih", false}, {"go test ./yok ./fiyat", ".", false},
		{"go test", "fiyat", false}, {"go test uzun/yok", ".", false}, {"pytest ./yok", ".", false},
	} {
		if got := pass.Covers(check(c.command, c.workdir)); got != c.covered {
			t.Errorf("%s (%s): covered = %v, want %v", c.command, c.workdir, got, c.covered)
		}
	}
	if missing := check("go test ./tarih", "tarih"); missing.Covers(check("go test ./yok", ".")) {
		t.Error("a run without tests counts as a pass")
	}
}

// Paket bulunamadığında çıktı bunu düşen bir testten ayırır.
func TestWrongGoTargetHint(t *testing.T) {
	tool, root := newTestTool(t)
	os.WriteFile(filepath.Join(root, "go.mod"), []byte("module m\n\ngo 1.21\n"), 0o644)
	os.Mkdir(filepath.Join(root, "p"), 0o755)
	os.WriteFile(filepath.Join(root, "p", "p_test.go"), []byte("package p\n\nimport \"testing\"\n\nfunc TestX(t *testing.T) { t.Fatal() }\n"), 0o644)
	for cmd, want := range map[string]bool{"go test ./p": true, "go test p": true, "go test .": false} {
		out, err := tool.Execute(context.Background(), args(cmd, "workdir", "p"))
		if err == nil || strings.Contains(out, "HINT: no test ran") != want {
			t.Errorf("%s: err=%v out=%q", cmd, err, out)
		}
	}
}
