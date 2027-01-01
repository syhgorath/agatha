package daemon_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/syhgorath/agatha/internal/agent"
	"github.com/syhgorath/agatha/internal/daemon"
	"github.com/syhgorath/agatha/internal/events"
	"github.com/syhgorath/agatha/internal/security"
	"github.com/syhgorath/agatha/internal/store"
)

// editModel, ilk istekte main.go'yu düzenlemek ister, sonra "bitti" der.
func editModel(t *testing.T) string {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			args, _ := json.Marshal(map[string]string{"path": "main.go", "old_text": "x := 1", "new_text": "x := 2"})
			json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{
				"role": "assistant", "content": "", "tool_calls": []any{map[string]any{"id": "c1", "type": "function",
					"function": map[string]any{"name": "edit_file", "arguments": string(args)}}}}}}})
			return
		}
		w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"bitti"}}]}`))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

type env struct {
	socket string
	store  *store.Store
	ws     string
	cancel context.CancelFunc
	done   chan error
}

func startDaemon(t *testing.T, timing daemon.Timing) *env {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	// macOS'ta Unix soket yolu 104 baytla sınırlıdır: kısa bir dizin kullan.
	dir, err := os.MkdirTemp("/tmp", "agd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	ctx, cancel := context.WithCancel(context.Background())
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ws := t.TempDir()
	os.WriteFile(filepath.Join(ws, "main.go"), []byte("x := 1\n"), 0o644)

	model := editModel(t)
	build := func(ctx context.Context, req daemon.Message, id string, ap security.Approver, bus *events.Bus, terminal func(source, line string)) (daemon.Runner, string, func(), error) {
		sess, err := agent.Build(ctx, agent.Options{SessionID: id, Workspace: req.Workspace, BaseURL: model, Model: "fake",
			Timeout: 5 * time.Second, Store: st, Approver: ap, Bus: bus, Terminal: terminal, ReadOnly: req.ReadOnly})
		if err != nil {
			return nil, "", nil, err
		}
		return sess.Engine, sess.Workspace, sess.Close, nil
	}
	e := &env{socket: filepath.Join(dir, "s"), store: st, ws: ws, cancel: cancel, done: make(chan error, 1)}
	srv, err := daemon.Listen(daemon.Config{SocketPath: e.socket, Build: build, Store: st, Timing: timing, ShutdownGrace: 2 * time.Second,
		OwnerAlive: func(_ int, started string) bool { return started == "başka süreç" }})
	if err != nil {
		t.Fatal(err)
	}
	go func() { e.done <- srv.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-e.done:
		case <-time.After(5 * time.Second):
			t.Error("daemon did not shut down")
		}
	})
	return e
}

var slow = daemon.Timing{ApprovalWarn: time.Hour, ApprovalTimeout: time.Hour, AbandonAfter: time.Hour}

func dial(t *testing.T, e *env) *daemon.Client {
	t.Helper()
	c, err := daemon.Dial(e.socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// until, verilen türde bir mesaj gelene kadar okur.
func until(t *testing.T, c *daemon.Client, typ string) daemon.Message {
	t.Helper()
	for {
		m, err := c.Recv()
		if err != nil {
			t.Fatalf("waiting for %s: %v", typ, err)
		}
		if m.Type == typ {
			return m
		}
		if m.Type == daemon.TypeError && typ != daemon.TypeError {
			t.Fatalf("waiting for %s, got error: %+v", typ, m)
		}
	}
}

func start(t *testing.T, e *env) (*daemon.Client, string) {
	t.Helper()
	c := dial(t, e)
	if err := c.Send(daemon.Message{Type: daemon.TypeStart, Prompt: "x'i 2 yap", Workspace: e.ws}); err != nil {
		t.Fatal(err)
	}
	m := until(t, c, daemon.TypeStarted)
	return c, m.SessionID
}

func approve(t *testing.T, c *daemon.Client, id string) {
	t.Helper()
	if err := c.Send(daemon.Message{Type: daemon.TypeApprove, SessionID: id, Responses: []security.Response{{Verdict: security.VerdictApprove}}}); err != nil {
		t.Fatal(err)
	}
}

func status(t *testing.T, e *env, id string) string {
	t.Helper()
	s, err := e.store.SessionStatus(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func fileContent(t *testing.T, e *env) string {
	b, _ := os.ReadFile(filepath.Join(e.ws, "main.go"))
	return string(b)
}

func TestStartApproveResult(t *testing.T) {
	e := startDaemon(t, slow)
	c, id := start(t, e)
	req := until(t, c, daemon.TypeApprovalRequest)
	if len(req.Requests) != 1 || !strings.Contains(req.Requests[0].Summary, "edit_file main.go") {
		t.Fatalf("approval request = %+v", req)
	}

	list, err := daemon.Request(e.socket, daemon.Message{Type: daemon.TypeList})
	if err != nil || len(list.Sessions) != 1 || !list.Sessions[0].Live || !list.Sessions[0].Waiting {
		t.Fatalf("list = %+v err = %v", list, err)
	}

	approve(t, c, id)
	res := until(t, c, daemon.TypeResult)
	if res.Answer != "bitti" || fileContent(t, e) != "x := 2\n" {
		t.Fatalf("result = %+v content = %q", res, fileContent(t, e))
	}
	waitFor(t, func() bool { return status(t, e, id) == store.StatusCompleted })
}

// İstemci onay beklerken koparsa oturum sürer; başka bir istemci bağlanıp
// bekleyen isteği alır ve yanıtlar.
func TestDetachAndAttach(t *testing.T) {
	e := startDaemon(t, slow)
	c, id := start(t, e)
	until(t, c, daemon.TypeApprovalRequest)
	c.Close()

	c2 := dial(t, e)
	c2.Send(daemon.Message{Type: daemon.TypeAttach, SessionID: id})
	req := until(t, c2, daemon.TypeApprovalRequest)
	if len(req.Requests) != 1 {
		t.Fatalf("attach did not replay pending approval: %+v", req)
	}
	approve(t, c2, id)
	if res := until(t, c2, daemon.TypeResult); res.Answer != "bitti" {
		t.Fatalf("result = %+v", res)
	}
	if fileContent(t, e) != "x := 2\n" {
		t.Fatal("edit not applied")
	}
}

// Onay süresi dolunca oturum duraklatılır ama bekler; kullanıcı sonradan
// bağlanıp onaylarsa kaldığı yerden sürer.
func TestPauseThenResume(t *testing.T) {
	e := startDaemon(t, daemon.Timing{ApprovalWarn: 50 * time.Millisecond, ApprovalTimeout: 150 * time.Millisecond, AbandonAfter: time.Hour})
	c, id := start(t, e)
	until(t, c, daemon.TypeApprovalRequest)
	until(t, c, daemon.TypeExpiringSoon)
	if m := until(t, c, daemon.TypeStatus); m.Status != store.StatusPaused {
		t.Fatalf("status = %+v", m)
	}
	waitFor(t, func() bool { return status(t, e, id) == store.StatusPaused })

	approve(t, c, id)
	if m := until(t, c, daemon.TypeStatus); m.Status != store.StatusActive {
		t.Fatalf("status after resume = %+v", m)
	}
	until(t, c, daemon.TypeResult)
	if fileContent(t, e) != "x := 2\n" {
		t.Fatal("edit not applied after resume")
	}
	waitFor(t, func() bool { return status(t, e, id) == store.StatusCompleted })
}

// Duraklatılmış oturum süre içinde devam ettirilmezse "abandoned" olur ve
// hiçbir değişiklik yapılmaz.
func TestPauseThenAbandon(t *testing.T) {
	e := startDaemon(t, daemon.Timing{ApprovalWarn: 20 * time.Millisecond, ApprovalTimeout: 50 * time.Millisecond, AbandonAfter: 100 * time.Millisecond})
	c, id := start(t, e)
	m := until(t, c, daemon.TypeError)
	if m.Status != store.StatusAbandoned || m.Code != daemon.ErrCodeFailed {
		t.Fatalf("final = %+v", m)
	}
	waitFor(t, func() bool { return status(t, e, id) == store.StatusAbandoned })
	if fileContent(t, e) != "x := 1\n" {
		t.Fatal("abandoned session changed files")
	}
}

func TestWorkspaceLease(t *testing.T) {
	e := startDaemon(t, slow)
	c, _ := start(t, e)
	until(t, c, daemon.TypeApprovalRequest)

	c2 := dial(t, e)
	c2.Send(daemon.Message{Type: daemon.TypeStart, Prompt: "p", Workspace: e.ws})
	if m := until(t, c2, daemon.TypeError); m.Code != daemon.ErrCodeBusy {
		t.Fatalf("second session on same workspace: %+v", m)
	}
	// Salt okunur oturum kilide takılmaz.
	c3 := dial(t, e)
	c3.Send(daemon.Message{Type: daemon.TypeStart, Prompt: "p", Workspace: e.ws, ReadOnly: true})
	until(t, c3, daemon.TypeStarted)
}

func TestCancel(t *testing.T) {
	e := startDaemon(t, slow)
	c, id := start(t, e)
	until(t, c, daemon.TypeApprovalRequest)
	if m, err := daemon.Request(e.socket, daemon.Message{Type: daemon.TypeCancel, SessionID: id}); err != nil || m.Type != daemon.TypeOK {
		t.Fatalf("cancel = %+v err %v", m, err)
	}
	if m := until(t, c, daemon.TypeError); m.Status != store.StatusFailed {
		t.Fatalf("final = %+v", m)
	}
	waitFor(t, func() bool { return status(t, e, id) == store.StatusFailed })
	if m, _ := daemon.Request(e.socket, daemon.Message{Type: daemon.TypeCancel, SessionID: id}); m.Code != daemon.ErrCodeNotFound {
		t.Fatalf("cancel finished session = %+v", m)
	}
}

func TestBadRequests(t *testing.T) {
	e := startDaemon(t, slow)
	for _, m := range []daemon.Message{
		{Type: "nope"},
		{Type: daemon.TypeStart, Prompt: "p"}, // workspace yok
		{Type: daemon.TypeStart, Prompt: "p", Workspace: "/does/not/exist"}, // geçersiz workspace
		{Type: daemon.TypeAttach, SessionID: "ghost"},                       // yok
		{Type: daemon.TypeApprove, SessionID: "ghost", Responses: []security.Response{{}}},
	} {
		r, err := daemon.Request(e.socket, m)
		if err != nil || r.Type != daemon.TypeError {
			t.Errorf("%+v → %+v, %v", m, r, err)
		}
	}
	// Bekleyen onay yokken onay: hata.
	c, id := start(t, e)
	until(t, c, daemon.TypeApprovalRequest)
	approve(t, c, id)
	until(t, c, daemon.TypeResult)

	conn, err := net.Dial("unix", e.socket)
	if err != nil {
		t.Fatal(err)
	}
	conn.Write([]byte("{not json\n"))
	buf := make([]byte, 256)
	n, _ := conn.Read(buf)
	conn.Close()
	if !strings.Contains(string(buf[:n]), "invalid JSON") {
		t.Fatalf("invalid JSON reply = %q", buf[:n])
	}
}

func TestSocketSafetyAndSingleInstance(t *testing.T) {
	e := startDaemon(t, slow)
	info, err := os.Stat(e.socket)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("socket perm = %o", info.Mode().Perm())
	}
	if dir, _ := os.Stat(filepath.Dir(e.socket)); dir.Mode().Perm()&0o077 != 0 {
		// MkdirTemp 0700 oluşturur; Listen var olan dizinin iznini değiştirmez.
		t.Fatalf("socket dir perm = %o", dir.Mode().Perm())
	}
	if _, err := daemon.Listen(daemon.Config{SocketPath: e.socket}); !errors.Is(err, daemon.ErrAlreadyRunning) {
		t.Fatalf("second daemon: %v", err)
	}

	// Yanıt vermeyen eski soket dosyası temizlenir.
	dir, _ := os.MkdirTemp("/tmp", "agd")
	defer os.RemoveAll(dir)
	stale := filepath.Join(dir, "s")
	os.WriteFile(stale, nil, 0o600)
	srv, err := daemon.Listen(daemon.Config{SocketPath: stale})
	if err != nil {
		t.Fatalf("stale socket not replaced: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { srv.Serve(ctx); close(done) }()
	cancel()
	<-done
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatal("socket not removed on shutdown")
	}
}

func TestShutdownCancelsSessions(t *testing.T) {
	e := startDaemon(t, slow)
	c, id := start(t, e)
	until(t, c, daemon.TypeApprovalRequest)
	e.cancel()
	select {
	case <-e.done:
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return")
	}
	waitFor(t, func() bool { return status(t, e, id) == store.StatusFailed })
	e.done <- nil // Cleanup'ın beklemesi için
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Faz 3b: daemon'da hâlâ çalışan bir oturum için "resume" reddedilir; aynı
// kimlikle ikinci bir motor başlatılıp canlı oturumun yerine geçmemeli.
func TestResumeRejectsLiveSessionAndMissingID(t *testing.T) {
	e := startDaemon(t, slow)
	c, id := start(t, e)
	until(t, c, daemon.TypeApprovalRequest) // oturum canlı, onay bekliyor

	r, err := daemon.Request(e.socket, daemon.Message{Type: daemon.TypeResume, SessionID: id})
	if err != nil || r.Type != daemon.TypeError || !strings.Contains(r.Error, "already running") {
		t.Fatalf("resume of a live session → %+v, %v", r, err)
	}
	r, err = daemon.Request(e.socket, daemon.Message{Type: daemon.TypeResume})
	if err != nil || r.Type != daemon.TypeError || !strings.Contains(r.Error, "session_id is required") {
		t.Fatalf("resume without id → %+v, %v", r, err)
	}
	// Canlı oturum etkilenmedi: onay verilince tamamlanır.
	approve(t, c, id)
	until(t, c, daemon.TypeResult)
	if got := fileContent(t, e); got != "x := 2\n" {
		t.Fatalf("live session disturbed: %q", got)
	}
}
