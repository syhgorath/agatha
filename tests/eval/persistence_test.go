package eval

import (
	"bytes"
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/syhgorath/agatha/internal/audit"
	"github.com/syhgorath/agatha/internal/engine"
	gitpkg "github.com/syhgorath/agatha/internal/git"
	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/security"
	"github.com/syhgorath/agatha/internal/store"
	"github.com/syhgorath/agatha/internal/tools"
	"github.com/syhgorath/agatha/internal/tools/shell"
)

// failingStore, gerçek depoyu sarar ve istenirse araç çağrısı kaydını
// başarısız yapar (2 fazlı tutarlılık senaryosu için).
type failingStore struct {
	*store.Store
	failToolCalls bool
}

func (f *failingStore) RecordToolCall(ctx context.Context, tc store.ToolCall, ap *store.Approval) error {
	if f.failToolCalls {
		return errors.New("disk I/O error")
	}
	return f.Store.RecordToolCall(ctx, tc, ap)
}

func gitRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	repo := t.TempDir()
	writeFiles(t, repo, files)
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "init"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return repo
}

type persistentSession struct {
	*session
	st *store.Store
	id string
}

func newPersistentSession(t *testing.T, repo string, ap security.Approver, failStore bool,
	script func(step int, msgs []llm.Message) llm.Message) *persistentSession {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "agatha.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	id := "sess-" + strings.ReplaceAll(t.Name(), "/", "-")
	cp, err := gitpkg.New(ctx, repo, id)
	if err != nil {
		t.Fatal(err)
	}

	model := &fakeModel{t: t, script: script}
	srv := httptest.NewServer(model)
	t.Cleanup(srv.Close)
	var log bytes.Buffer
	reg := tools.NewWorkspaceRegistry(repo)
	bash := shell.New(repo)
	t.Cleanup(func() { bash.Close() })
	reg.Register(bash)
	eng := engine.New(llm.NewClient(srv.URL, "", "fake", 5*time.Second), reg, nil,
		engine.Config{Approver: ap, Audit: audit.New(&log), SessionID: id, Workspace: repo, Model: "fake", Provider: "test",
			Store: &failingStore{Store: st, failToolCalls: failStore}, Checkpointer: cp})
	return &persistentSession{session: &session{model: model, eng: eng, audit: &log}, st: st, id: id}
}

func count(t *testing.T, st *store.Store, query string, args ...any) int {
	t.Helper()
	var n int
	if err := st.DB().QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Kalıcılık: oturum, araç çağrıları, onaylar, token kullanımı, checkpoint ve
// olaylar SQLite'a yazılır; onaylı bir değişiklikten önce checkpoint alınır.
func TestPersistenceRecordsSession(t *testing.T) {
	repo := gitRepo(t, map[string]string{"main.go": "x := 1\n"})
	s := newPersistentSession(t, repo, &approverFunc{decide: alwaysApprove}, false, func(step int, msgs []llm.Message) llm.Message {
		switch step {
		case 1:
			return call("c1", "read_file", `{"path":"main.go"}`)
		case 2:
			return edit("c2", "main.go", "x := 1", "x := 2")
		default:
			return answer("tamam")
		}
	})
	if _, err := s.eng.Run(context.Background(), "x'i 2 yap"); err != nil {
		t.Fatal(err)
	}

	if st, _ := s.st.SessionStatus(context.Background(), s.id); st != store.StatusCompleted {
		t.Fatalf("session status = %s", st)
	}
	if n := count(t, s.st, "SELECT COUNT(*) FROM tool_calls WHERE session_id = ?", s.id); n != 2 {
		t.Fatalf("tool_calls = %d", n)
	}
	if n := count(t, s.st, "SELECT COUNT(*) FROM approvals a JOIN tool_calls t ON t.id = a.tool_call_id WHERE t.tool_name = 'edit_file' AND a.decision = 'approved' AND a.actor = 'user'"); n != 1 {
		t.Fatalf("approvals = %d", n)
	}
	if n := count(t, s.st, "SELECT COUNT(*) FROM token_usage WHERE session_id = ?", s.id); n != 4 { // son çağrı: "test edilmedi" sorusu
		t.Fatalf("token_usage = %d", n)
	}
	// Yalnızca değişiklik içeren adımdan önce checkpoint alınır (okuma adımında alınmaz).
	if n := count(t, s.st, "SELECT COUNT(*) FROM checkpoints WHERE session_id = ? AND reason LIKE 'step%'", s.id); n != 1 {
		t.Fatalf("checkpoints = %d", n)
	}
	if n := count(t, s.st, "SELECT COUNT(*) FROM checkpoints WHERE session_id = ? AND reason = ?", s.id, store.CheckpointEnd); n != 1 {
		t.Fatalf("end checkpoints = %d", n)
	}
	if n := count(t, s.st, "SELECT COUNT(*) FROM events WHERE session_id = ? AND kind = 'ApprovalRequested'", s.id); n != 1 {
		t.Fatalf("approval events = %d", n)
	}
}

// Batch atomikliği: aynı adımda ikinci düzenleme yazılamazsa birincisi de
// checkpoint'e geri alınır ve model bunu öğrenir.
func TestBatchRollbackWhenAWriteFails(t *testing.T) {
	repo := gitRepo(t, map[string]string{"a.go": "a := 1\n"})
	// ro/b.go'nun dizini salt okunur: atomik yazım (geçici dosya + rename) başarısız olur.
	sub := filepath.Join(repo, "ro")
	writeFiles(t, repo, map[string]string{"ro/b.go": "b := 1\n"})
	if err := os.Chmod(sub, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(sub, 0o755) })
	if os.Geteuid() == 0 {
		t.Skip("root can write to read-only directories")
	}

	s := newPersistentSession(t, repo, &approverFunc{decide: alwaysApprove}, false, func(step int, msgs []llm.Message) llm.Message {
		if step == 1 {
			return batch(editCall("c1", "a.go", "a := 1", "a := 2"), editCall("c2", "ro/b.go", "b := 1", "b := 2"))
		}
		return answer("b.go yazılamadı")
	})
	if _, err := s.eng.Run(context.Background(), "ikisini de değiştir"); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, filepath.Join(repo, "a.go")); got != "a := 1\n" {
		t.Fatalf("a.go not rolled back: %q", got)
	}
	reply := lastToolOutput(s.model.requests[1])
	if !strings.Contains(reply, "ROLLED BACK") || !strings.Contains(reply, "a.go") {
		t.Fatalf("model not told about rollback: %q", reply)
	}
	if !strings.Contains(s.audit.String(), `"event":"rollback"`) {
		t.Fatalf("rollback not audited:\n%s", s.audit.String())
	}
}

// 2 fazlı tutarlılık: değişiklik diske yazılır ama kaydedilemezse geri alınır,
// db_write_failed audit'e düşer ve oturum durur.
func TestTwoPhaseConsistencyRollsBackOnDBFailure(t *testing.T) {
	repo := gitRepo(t, map[string]string{"main.go": "x := 1\n"})
	s := newPersistentSession(t, repo, &approverFunc{decide: alwaysApprove}, true, func(step int, msgs []llm.Message) llm.Message {
		if step == 1 {
			return edit("c1", "main.go", "x := 1", "x := 2")
		}
		return answer("?")
	})
	_, err := s.eng.Run(context.Background(), "değiştir")
	if err == nil || !strings.Contains(err.Error(), "disk I/O error") || !strings.Contains(err.Error(), "ROLLED BACK") {
		t.Fatalf("err = %v", err)
	}
	if got := readFile(t, filepath.Join(repo, "main.go")); got != "x := 1\n" {
		t.Fatalf("change survived a failed DB write: %q", got)
	}
	if !strings.Contains(s.audit.String(), `"event":"db_write_failed"`) {
		t.Fatalf("db_write_failed not audited:\n%s", s.audit.String())
	}
	if st, _ := s.st.SessionStatus(context.Background(), s.id); st != store.StatusFailed {
		t.Fatalf("session status = %s", st)
	}
	if len(s.model.requests) != 1 {
		t.Fatalf("session continued after DB failure: %d model calls", len(s.model.requests))
	}
}

// Kabuk komutunun başarısız olması (ör. kırmızı test) dosya yazımı hatası
// değildir: aynı adımdaki düzenleme geri alınmaz.
func TestFailingCommandDoesNotRollBackEdit(t *testing.T) {
	repo := gitRepo(t, map[string]string{"main.go": "x := 1\n"})
	s := newPersistentSession(t, repo, &approverFunc{decide: alwaysApprove}, false, func(step int, msgs []llm.Message) llm.Message {
		if step == 1 {
			return batch(editCall("c1", "main.go", "x := 1", "x := 2"), bashCall("c2", "sh -c 'echo test failed; exit 1'"))
		}
		return answer("test hâlâ kırmızı")
	})
	if _, err := s.eng.Run(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, filepath.Join(repo, "main.go")); got != "x := 2\n" {
		t.Fatalf("edit must survive a failing command: %q", got)
	}
	reply := lastToolOutput(s.model.requests[1])
	if !strings.Contains(reply, "exit_code: 1") || strings.Contains(reply, "ROLLED BACK") {
		t.Fatalf("reply = %q", reply)
	}
}
