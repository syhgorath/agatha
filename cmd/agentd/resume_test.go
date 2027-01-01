package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/syhgorath/agatha/internal/agent"
	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/store"
)

// resumeModel: ilk oturumda bir düzenleme ister; sürdürüldüğünde (son mesaj
// "resumed" notuysa) düzenlemeyi yeniden ister, sonucunu görünce bitirir.
type resumeModel struct {
	mu          sync.Mutex
	resumedSeen []llm.Message // sürdürmede modele giden ilk istek
}

func (m *resumeModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	var req struct {
		Messages []llm.Message `json:"messages"`
	}
	json.NewDecoder(r.Body).Decode(&req)
	last := req.Messages[len(req.Messages)-1]
	edit := func(id string) map[string]any {
		args, _ := json.Marshal(map[string]string{"path": "main.go", "old_text": "x := 1", "new_text": "x := 2"})
		return map[string]any{"role": "assistant", "content": "", "tool_calls": []any{map[string]any{"id": id, "type": "function",
			"function": map[string]any{"name": "edit_file", "arguments": string(args)}}}}
	}
	var reply any
	switch {
	case last.Role == llm.RoleUser && strings.Contains(last.Content, "has now been resumed"):
		m.mu.Lock()
		m.resumedSeen = req.Messages
		m.mu.Unlock()
		reply = edit("c2")
	case last.Role == llm.RoleTool && last.ToolCallID == "c2", strings.Contains(last.Content, "no test run in this session"):
		reply = map[string]any{"role": "assistant", "content": "bitti"}
	default:
		reply = edit("c1")
	}
	json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": reply}}})
}

// pauseOneShot, tek seferlik bir oturumu onay beklerken duraklatır ve kimliğini döner.
func pauseOneShot(t *testing.T, model, ws, db string, flags ...string) string {
	t.Helper()
	defer func(w, to time.Duration) { defaultApprovalWarn, defaultApprovalTimeout = w, to }(defaultApprovalWarn, defaultApprovalTimeout)
	defaultApprovalWarn, defaultApprovalTimeout = 20*time.Millisecond, 60*time.Millisecond
	pr, pw := io.Pipe()
	defer pw.Close()
	var errOut syncBuffer
	code := run(context.Background(), append([]string{"--ollama-url", model, "--workspace", ws, "--db", db, "--audit-log", ""}, append(flags, "x'i 2 yap")...),
		runEnv{stdin: pr, stdout: io.Discard, stderr: &errOut, interactive: true})
	if code != exitPaused || !strings.Contains(errOut.String(), "agentd --resume") {
		t.Fatalf("first run: exit %d\n%s", code, errOut.String())
	}
	st, err := store.Open(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	list, _ := st.ListSessions(context.Background(), 1)
	if len(list) != 1 || list[0].Status != store.StatusPaused {
		t.Fatalf("session = %+v", list)
	}
	return list[0].ID
}

func sessionStatus(t *testing.T, db, id string) string {
	t.Helper()
	st, err := store.Open(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s, _ := st.SessionStatus(context.Background(), id)
	return s
}

// Faz 3b: onay beklerken duraklatılan oturum, kayıtlı geçmişinden sürdürülür.
// Yarım kalan çağrı yeniden çalıştırılmaz; model kesintiyi görür ve işi bitirir.
func TestResumePausedOneShotSession(t *testing.T) {
	m := &resumeModel{}
	srv := httptest.NewServer(m)
	defer srv.Close()
	ws := t.TempDir()
	os.WriteFile(filepath.Join(ws, "main.go"), []byte("x := 1\n"), 0o644)
	db := filepath.Join(t.TempDir(), "a.db")
	id := pauseOneShot(t, srv.URL, ws, db)
	if b, _ := os.ReadFile(filepath.Join(ws, "main.go")); string(b) != "x := 1\n" {
		t.Fatal("paused session changed the file")
	}

	e, out, errOut := env("a\n", true)
	code := run(context.Background(), []string{"--ollama-url", srv.URL, "--db", db, "--audit-log", "", "--resume", id, "sonra testleri çalıştır"}, e)
	if code != 0 || out.String() != "bitti\n" {
		t.Fatalf("resume: exit %d out %q\n%s", code, out, errOut)
	}
	if b, _ := os.ReadFile(filepath.Join(ws, "main.go")); string(b) != "x := 2\n" {
		t.Fatalf("content = %q (workspace must come from the stored session)", b)
	}
	if st := sessionStatus(t, db, id); st != store.StatusCompleted {
		t.Fatalf("status = %s", st)
	}
	interrupted, extra := false, false
	for _, msg := range m.resumedSeen {
		if msg.Role == llm.RoleTool && msg.ToolCallID == "c1" && strings.Contains(msg.Content, "INTERRUPTED") {
			interrupted = true
		}
		if msg.Role == llm.RoleUser && strings.Contains(msg.Content, "sonra testleri çalıştır") {
			extra = true
		}
	}
	if !interrupted || !extra {
		t.Fatalf("interrupted=%v extra=%v in resumed request: %+v", interrupted, extra, m.resumedSeen)
	}

	// Tamamlanmış oturum yeniden sürdürülemez.
	e, _, errOut = env("", false)
	if code := run(context.Background(), []string{"--ollama-url", srv.URL, "--db", db, "--audit-log", "", "--resume", id}, e); code != 1 ||
		!strings.Contains(errOut.String(), "status is completed") {
		t.Fatalf("second resume: exit %d\n%s", code, errOut)
	}
}

func TestResumeRejectsOtherWorkspaceAndMissingDB(t *testing.T) {
	m := &resumeModel{}
	srv := httptest.NewServer(m)
	defer srv.Close()
	ws := t.TempDir()
	os.WriteFile(filepath.Join(ws, "main.go"), []byte("x := 1\n"), 0o644)
	db := filepath.Join(t.TempDir(), "a.db")
	id := pauseOneShot(t, srv.URL, ws, db)

	e, _, errOut := env("", false)
	if code := run(context.Background(), []string{"--ollama-url", srv.URL, "--db", db, "--audit-log", "", "--workspace", t.TempDir(), "--resume", id}, e); code != 2 ||
		!strings.Contains(errOut.String(), "başka bir workspace") {
		t.Fatalf("other workspace: exit %d\n%s", code, errOut)
	}
	e, _, errOut = env("", false)
	if code := run(context.Background(), []string{"--ollama-url", srv.URL, "--db", "", "--audit-log", "", "--resume", id}, e); code != 2 {
		t.Fatalf("no db: exit %d\n%s", code, errOut)
	}
	if st := sessionStatus(t, db, id); st != store.StatusPaused {
		t.Fatalf("rejected resume changed status to %s", st)
	}
}

// Daemon yeniden başladıktan sonra yarım oturum daemon'da sürdürülür.
func TestDaemonResumesPausedSession(t *testing.T) {
	m := &resumeModel{}
	srv := httptest.NewServer(m)
	defer srv.Close()
	ws := t.TempDir()
	os.WriteFile(filepath.Join(ws, "main.go"), []byte("x := 1\n"), 0o644)
	db := filepath.Join(t.TempDir(), "a.db")
	id := pauseOneShot(t, srv.URL, ws, db, "--goal", "grep 2 main.go")

	dir, _ := os.MkdirTemp("/tmp", "agd")
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "s")
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan int, 1)
	var serveErr syncBuffer
	go func() {
		served <- run(ctx, []string{"serve", "--socket", socket, "--ollama-url", srv.URL, "--audit-log", "", "--db", db},
			runEnv{stdin: strings.NewReader(""), stdout: io.Discard, stderr: &serveErr})
	}()
	defer func() { cancel(); <-served }()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(socket); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("daemon did not start:\n%s", serveErr.String())
		}
	}

	e, out, errOut := env("a\n", true)
	if code := run(context.Background(), []string{"--daemon", "--socket", socket, "--resume", id}, e); code != 0 || out.String() != "bitti\n\nHedef tuttu: `grep 2 main.go`\n" {
		t.Fatalf("daemon resume: exit %d out %q\n%s\nserve:\n%s", code, out, errOut, serveErr.String())
	}
	if b, _ := os.ReadFile(filepath.Join(ws, "main.go")); string(b) != "x := 2\n" {
		t.Fatalf("content = %q", b)
	}
	if st := sessionStatus(t, db, id); st != store.StatusCompleted {
		t.Fatalf("status = %s", st)
	}
}

// Hedef kayıtla birlikte sürer; --goal "" onu kaldırır, tutmayan hedef hata kodu döner.
func TestResumeKeepsTheGoal(t *testing.T) {
	srv := httptest.NewServer(&resumeModel{})
	defer srv.Close()
	for _, c := range []struct {
		flags []string
		code  int
		out   string
	}{
		{nil, 0, "Hedef tuttu: `grep 2 main.go`"},
		{[]string{"--goal", ""}, 0, "bitti\n"},
		{[]string{"--goal", "grep 3 main.go"}, 1, ""},
	} {
		ws := t.TempDir()
		os.WriteFile(filepath.Join(ws, "main.go"), []byte("x := 1\n"), 0o644)
		db := filepath.Join(t.TempDir(), "a.db")
		id := pauseOneShot(t, srv.URL, ws, db, "--goal", "grep 2 main.go")
		e, out, errOut := env("a\n", true)
		args := append([]string{"--ollama-url", srv.URL, "--db", db, "--audit-log", "", "--resume", id}, c.flags...)
		code := run(context.Background(), args, e)
		if code != c.code || !strings.Contains(out.String(), c.out) || (c.flags != nil && strings.Contains(out.String(), "tuttu")) {
			t.Errorf("%q: exit %d out %q\n%s", c.flags, code, out, errOut)
		}
	}
}

func TestGoalCommand(t *testing.T) {
	sess, err := agent.Build(context.Background(), agent.Options{SessionID: "s", Workspace: t.TempDir(), BaseURL: "http://127.0.0.1:1", Model: "m", LogDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	for _, c := range [][3]string{{"", "Hedef yok", ""}, {"go test ./...", "Hedef kondu", "go test ./..."}, {"", "go test ./...", "go test ./..."}, {"kapat", "kaldırıldı", ""}} {
		if out, err := goalCommand(sess.Engine, c[0]); err != nil || !strings.Contains(out, c[1]) || sess.Engine.Goal() != c[2] {
			t.Errorf("/hedef %s = %q %v, goal %q", c[0], out, err, sess.Engine.Goal())
		}
	}
}
