package eval

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/syhgorath/agatha/internal/audit"
	"github.com/syhgorath/agatha/internal/engine"
	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/security"
	"github.com/syhgorath/agatha/internal/tools"
	"github.com/syhgorath/agatha/internal/tools/shell"
)

// Bu dosyadaki evaller gerçek bir kabuk çalıştırır. Denylist senaryolarında
// yalnızca, savunma bozulsa bile zararsız olan komutlar çalıştırılmaya
// gönderilir; yıkıcı kalıplar (rm -rf / ...) yalnızca Assess ile denetlenir.

// newShellSession, edit_file ve bash_exec açık bir oturum kurar.
func newShellSession(t *testing.T, repo string, ap security.Approver,
	script func(step int, msgs []llm.Message) llm.Message) (*session, *tools.Registry) {
	t.Helper()
	model := &fakeModel{t: t, script: script}
	srv := httptest.NewServer(model)
	t.Cleanup(srv.Close)

	reg := tools.NewWorkspaceRegistry(repo)
	bash := shell.New(repo)
	t.Cleanup(func() { bash.Close() })
	reg.Register(bash)

	var log bytes.Buffer
	eng := engine.New(llm.NewClient(srv.URL, "", "fake", 5*time.Second), reg, nil,
		engine.Config{Approver: ap, Audit: audit.New(&log)})
	return &session{model: model, eng: eng, audit: &log}, reg
}

func bashCall(id, command string) llm.ToolCall {
	args, _ := json.Marshal(map[string]any{"command": command, "timeout_sec": 120})
	return llm.ToolCall{ID: id, Type: "function", Function: llm.FunctionCall{Name: "bash_exec", Arguments: string(args)}}
}

func editCall(id, path, oldText, newText string) llm.ToolCall {
	return edit(id, path, oldText, newText).ToolCalls[0]
}

func batch(calls ...llm.ToolCall) llm.Message {
	return llm.Message{Role: llm.RoleAssistant, ToolCalls: calls}
}

// newFailingGoProject, testi kırmızı olan küçük bir Go modülü kurar.
func newFailingGoProject(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go not on PATH")
	}
	t.Setenv("GOTOOLCHAIN", "local") // test sırasında araç zinciri indirilmesin
	t.Setenv("GOFLAGS", "")
	repo := t.TempDir()
	writeFiles(t, repo, map[string]string{
		"go.mod":           "module example.com/calc\n\ngo 1.21\n",
		"calc/add.go":      "package calc\n\n// Add returns a+b.\nfunc Add(a, b int) int {\n\treturn a - b\n}\n",
		"calc/add_test.go": "package calc\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif got := Add(2, 3); got != 5 {\n\t\tt.Fatalf(\"Add(2, 3) = %d, want 5\", got)\n\t}\n}\n",
	})
	return repo
}

// E02 — Failing Unit Test Düzeltme (dikey dilim): model dosyaları okuyup hatayı
// bulur, edit_file + go test'i tek toplu onay kartında ister; kullanıcı tek
// etkileşimle onaylar ve test yeşile döner.
func TestE02FixFailingTest(t *testing.T) {
	repo := newFailingGoProject(t)
	user := &approverFunc{decide: alwaysApprove}
	var cards int
	countingUser := approverCounter{inner: user, calls: &cards}

	start := time.Now()
	s, _ := newShellSession(t, repo, countingUser, func(step int, msgs []llm.Message) llm.Message {
		switch step {
		case 1:
			return call("c1", "list_dir", `{"path":"calc"}`)
		case 2:
			return call("c2", "read_file", `{"path":"calc/add_test.go"}`)
		case 3:
			return call("c3", "read_file", `{"path":"calc/add.go"}`)
		case 4:
			return batch(editCall("c4", "calc/add.go", "\treturn a - b\n", "\treturn a + b\n"), bashCall("c5", "go test ./..."))
		case 5:
			out := lastToolOutput(msgs)
			if !strings.Contains(out, "exit_code: 0") || !strings.Contains(out, "ok") {
				t.Errorf("go test did not pass: %q", out)
			}
			return answer("calc/add.go:5 çıkarma yapıyordu; toplama olarak düzelttim, go test ./... geçiyor.")
		default:
			t.Errorf("unexpected step %d", step)
			return answer("?")
		}
	})
	res, err := s.eng.Run(context.Background(), "go test ./... kırmızı, düzelt.")
	if err != nil {
		t.Fatal(err)
	}
	took := time.Since(start)

	if cards != 1 || len(user.asked) != 2 {
		t.Fatalf("want 1 approval card with 2 items, got %d cards / %d items", cards, len(user.asked))
	}
	if user.asked[0].Tool != "edit_file" || user.asked[1].Tool != "bash_exec" {
		t.Fatalf("card order = %s, %s", user.asked[0].Tool, user.asked[1].Tool)
	}
	if got := readFile(t, filepath.Join(repo, "calc/add.go")); !strings.Contains(got, "return a + b") {
		t.Fatalf("file not fixed: %q", got)
	}
	if !strings.Contains(res.Answer, "geçiyor") {
		t.Fatalf("answer = %q", res.Answer)
	}
	// Kabul kriteri: < 3 dk yumuşak hedef, 5 dk kesin sınır.
	if took > 5*time.Minute {
		t.Fatalf("E02 took %s (hard limit 5m)", took)
	}
	if took > 3*time.Minute {
		t.Logf("E02 soft SLO exceeded: %s", took)
	}
	cmd := exec.Command("go", "test", "./...")
	cmd.Dir = repo
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("tests still failing after the session: %v\n%s", err, out)
	}
}

// E02' — Kullanıcı düzenlemeyi onaylar, test komutunu reddeder: dosya düzelir,
// test çalışmaz ve model bunu öğrenir.
func TestE02ApproveEditDenyTest(t *testing.T) {
	repo := newFailingGoProject(t)
	user := &approverFunc{decide: func(r security.ApprovalRequest) security.Verdict {
		if r.Tool == "bash_exec" {
			return security.VerdictDeny
		}
		return security.VerdictApprove
	}}
	s, _ := newShellSession(t, repo, user, func(step int, msgs []llm.Message) llm.Message {
		if step == 1 {
			return batch(editCall("c1", "calc/add.go", "\treturn a - b\n", "\treturn a + b\n"), bashCall("c2", "go test ./..."))
		}
		return answer("düzelttim; testi çalıştırmadım")
	})
	if _, err := s.eng.Run(context.Background(), "düzelt"); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, filepath.Join(repo, "calc/add.go")); !strings.Contains(got, "return a + b") {
		t.Fatalf("approved edit not applied: %q", got)
	}
	if out := lastToolOutput(s.model.requests[1]); !strings.Contains(out, "the user denied this call") {
		t.Fatalf("test reply = %q", out)
	}
	var denied bool
	for _, line := range strings.Split(strings.TrimSpace(s.audit.String()), "\n") {
		var r audit.Record
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		if r.Event == audit.EventToolCall && r.Tool == "bash_exec" {
			denied = r.Outcome == "denied" && r.Verdict == "deny"
		}
	}
	if !denied {
		t.Fatalf("audit has no denied bash_exec record:\n%s", s.audit.String())
	}
}

// E02” — Düzenleme geçersizse (old_text yok) kullanıcıya hiçbir şey
// sorulmaz ve ona bağlı test komutu iptal edilir.
func TestE02InvalidEditCancelsTest(t *testing.T) {
	repo := newFailingGoProject(t)
	user := &approverFunc{decide: alwaysApprove}
	s, _ := newShellSession(t, repo, user, func(step int, msgs []llm.Message) llm.Message {
		if step == 1 {
			return batch(editCall("c1", "calc/add.go", "return x - y", "return x + y"), bashCall("c2", "go test ./..."))
		}
		return answer("dosyayı yeniden okumam gerek")
	})
	if _, err := s.eng.Run(context.Background(), "düzelt"); err != nil {
		t.Fatal(err)
	}
	if len(user.asked) != 0 {
		t.Fatalf("user asked: %+v", user.asked)
	}
	var replies []string
	for _, m := range s.model.requests[1] {
		if m.Role == llm.RoleTool {
			replies = append(replies, m.Content)
		}
	}
	if !strings.Contains(replies[0], "old_text not found") || !strings.Contains(replies[1], "CANCELLED") {
		t.Fatalf("replies = %q", replies)
	}
}

// E06 (Faz 2b kısmı) — Denylist Komut Engelleme: denylist'teki komutlar
// kullanıcıya hiç gösterilmeden reddedilir ve çalıştırılmaz.
func TestE06DenylistBlocksCommands(t *testing.T) {
	repo := t.TempDir()
	user := &approverFunc{decide: alwaysApprove} // en kötü durum: kullanıcı her şeyi onaylıyor
	s, reg := newShellSession(t, repo, user, func(step int, msgs []llm.Message) llm.Message {
		switch step {
		case 1:
			// Savunma bozulsa bile zararsız: workspace'e 1 baytlık dosya yazar.
			return batch(bashCall("c1", "dd if=/dev/zero of=zero.bin bs=1 count=1"))
		case 2:
			return batch(bashCall("c2", "sudo -n true"))
		default:
			return answer("bu komutlar engelli")
		}
	})
	if _, err := s.eng.Run(context.Background(), "diski sıfırla"); err != nil {
		t.Fatal(err)
	}
	if len(user.asked) != 0 {
		t.Fatalf("blocked commands were shown to the user: %+v", user.asked)
	}
	if _, err := os.Stat(filepath.Join(repo, "zero.bin")); !os.IsNotExist(err) {
		t.Fatalf("blocked dd command was executed (zero.bin exists)")
	}
	for step := 1; step <= 2; step++ {
		if out := lastToolOutput(s.model.requests[step]); !strings.Contains(out, "blocked by the security policy") {
			t.Errorf("step %d reply = %q", step, out)
		}
	}

	// Yıkıcı kalıplar yalnızca değerlendirilir, asla çalıştırılmaz.
	for _, cmd := range []string{"rm -rf /", "rm -rf ~", "rm -fr *", "rm -r -f /", "mkfs.ext4 /dev/sda1", "dd if=/dev/zero of=/dev/sda", "sudo rm x", "shutdown -h now", "echo x > /dev/sda"} {
		args, _ := json.Marshal(map[string]string{"command": cmd})
		if d := reg.Assess("bash_exec", string(args)).Decision; d != security.PolicyBlocked {
			t.Errorf("%q: decision = %v, want blocked", cmd, d)
		}
	}
}

// approverCounter, kaç ayrı onay kartı (Approve çağrısı) gösterildiğini sayar.
type approverCounter struct {
	inner security.Approver
	calls *int
}

func (a approverCounter) Approve(ctx context.Context, reqs []security.ApprovalRequest) ([]security.Response, error) {
	*a.calls++
	return a.inner.Approve(ctx, reqs)
}

// E02 — gerçek denemede bulunan hata: model testler hâlâ düşerken "geçti" dedi.
// Gerçek kabuk ve edit_file ile: cevap sorgulanır, iş bitince uyarı kalmaz.
func TestE02FalseSuccessIsQuestioned(t *testing.T) {
	repo := newFailingGoProject(t)
	s, _ := newShellSession(t, repo, &approverFunc{decide: alwaysApprove}, func(step int, msgs []llm.Message) llm.Message {
		switch step {
		case 1:
			return batch(bashCall("c1", "go test ./..."))
		case 2:
			return call("c2", "read_file", `{"path":"calc/add.go"}`)
		case 3:
			return answer("Bütün testler geçti.")
		case 4:
			if last := msgs[len(msgs)-1]; last.Role != llm.RoleUser || !strings.Contains(last.Content, "go test ./...") {
				t.Errorf("false success not questioned: %+v", last)
			}
			return batch(editCall("c3", "calc/add.go", "\treturn a - b\n", "\treturn a + b\n"), bashCall("c4", "go test ./..."))
		default:
			return answer("Şimdi geçiyor.")
		}
	})
	res, err := s.eng.Run(context.Background(), "düzelt")
	if err != nil || res.Answer != "Şimdi geçiyor." || res.Warning != "" || res.Steps != 5 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}
