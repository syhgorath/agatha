package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/syhgorath/agatha/internal/store"
)

func editServer(t *testing.T) string {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1)%2 == 1 {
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

// syncBuffer, goroutine'ler arası güvenli bir yazma tamponudur.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

// Tek seferlik kipte onay süresi dolarsa oturum "paused" kaydedilir ve
// agentd 3 koduyla çıkar; dosya değişmez.
func TestOneShotApprovalTimeoutPauses(t *testing.T) {
	defer func(w, to time.Duration) { defaultApprovalWarn, defaultApprovalTimeout = w, to }(defaultApprovalWarn, defaultApprovalTimeout)
	defaultApprovalWarn, defaultApprovalTimeout = 50*time.Millisecond, 150*time.Millisecond

	ws := t.TempDir()
	os.WriteFile(filepath.Join(ws, "main.go"), []byte("x := 1\n"), 0o644)
	db := filepath.Join(t.TempDir(), "a.db")
	pr, pw := io.Pipe() // kimse yanıt yazmıyor
	defer pw.Close()
	var errOut syncBuffer
	code := run(context.Background(), []string{"--ollama-url", editServer(t), "--workspace", ws, "--db", db, "--audit-log", "", "x"},
		runEnv{stdin: pr, stdout: io.Discard, stderr: &errOut, interactive: true})
	if code != exitPaused {
		t.Fatalf("exit = %d, stderr:\n%s", code, errOut.String())
	}
	if !strings.Contains(errOut.String(), "approval_expiring_soon") || !strings.Contains(errOut.String(), "duraklatıldı") {
		t.Fatalf("stderr:\n%s", errOut.String())
	}
	if b, _ := os.ReadFile(filepath.Join(ws, "main.go")); string(b) != "x := 1\n" {
		t.Fatal("file changed")
	}
	st, err := store.Open(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	list, _ := st.ListSessions(context.Background(), 1)
	if len(list) != 1 || list[0].Status != store.StatusPaused || list[0].OwnerPID != os.Getpid() || list[0].OwnerStarted == "" {
		t.Fatalf("session = %+v", list)
	}

	// Sonraki açılışta çökme kurtarma: sahibi (bu süreç) hâlâ yaşıyor, dokunulmaz.
	rep, _ := st.Recover(context.Background(), func(int, string) bool { return true })
	if len(rep.Skipped) != 1 {
		t.Fatalf("recover = %+v", rep)
	}
}

// Uçtan uca daemon: serve → --daemon ile istek → terminalden onay → sonuç;
// sessions listesi; cancel.
func TestDaemonEndToEnd(t *testing.T) {
	dir, _ := os.MkdirTemp("/tmp", "agd")
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "s")
	model := editServer(t)

	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan int, 1)
	var serveErr syncBuffer
	go func() {
		served <- run(ctx, []string{"serve", "--socket", socket, "--ollama-url", model, "--audit-log", "", "--db", filepath.Join(t.TempDir(), "a.db")},
			runEnv{stdin: strings.NewReader(""), stdout: io.Discard, stderr: &serveErr})
	}()
	defer func() {
		cancel()
		select {
		case <-served:
		case <-time.After(5 * time.Second):
			t.Error("serve did not stop")
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(socket); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("daemon did not start:\n%s", serveErr.String())
		}
		time.Sleep(10 * time.Millisecond)
	}

	ws := t.TempDir()
	os.WriteFile(filepath.Join(ws, "main.go"), []byte("x := 1\n"), 0o644)
	e, out, errOut := env("a\n", true)
	code := run(context.Background(), []string{"--daemon", "--socket", socket, "--workspace", ws, "x'i 2 yap"}, e)
	if code != 0 || out.String() != "bitti\n" {
		t.Fatalf("submit: code=%d out=%q stderr:\n%s", code, out, errOut)
	}
	if !strings.Contains(errOut.String(), "ONAY GEREKİYOR") || !strings.Contains(errOut.String(), "daemon'da başladı") {
		t.Fatalf("stderr:\n%s", errOut)
	}
	if b, _ := os.ReadFile(filepath.Join(ws, "main.go")); string(b) != "x := 2\n" {
		t.Fatalf("content = %q", b)
	}

	e, out, _ = env("", false)
	if code := run(context.Background(), []string{"sessions", "--socket", socket}, e); code != 0 || !strings.Contains(out.String(), "completed") {
		t.Fatalf("sessions: code=%d out=%q", code, out)
	}

	// Terminal yokken istemci onay veremez; oturum bekler, iptal edilebilir.
	os.WriteFile(filepath.Join(ws, "main.go"), []byte("x := 1\n"), 0o644)
	detached := func() string {
		t.Helper()
		followCtx, stopFollow := context.WithCancel(context.Background())
		defer stopFollow()
		var followErr syncBuffer
		followed := make(chan int, 1)
		go func() {
			followed <- run(followCtx, []string{"--daemon", "--socket", socket, "--workspace", ws, "x"},
				runEnv{stdin: strings.NewReader(""), stdout: io.Discard, stderr: &followErr})
		}()
		deadline := time.Now().Add(5 * time.Second)
		for !strings.Contains(followErr.String(), "agentd attach") {
			if time.Now().After(deadline) {
				t.Fatalf("no attach hint:\n%s", followErr.String())
			}
			time.Sleep(10 * time.Millisecond)
		}
		id := strings.Fields(strings.SplitN(followErr.String(), "oturum ", 2)[1])[0]
		stopFollow()
		if c := <-followed; c != 130 {
			t.Fatalf("detach exit = %d", c)
		}
		return id
	}

	// Bırakılan oturuma yeniden bağlanan, bekleyen onayı görür ve yanıtlar.
	id := detached()
	e, out, errOut = env("a\n", true)
	attachCtx, stopAttach := context.WithTimeout(context.Background(), 10*time.Second)
	defer stopAttach()
	if code := run(attachCtx, []string{"attach", "--socket", socket, id}, e); code != 0 || out.String() != "bitti\n" || !strings.Contains(errOut.String(), "ONAY GEREKİYOR") {
		t.Fatalf("attach: code=%d out=%q stderr:\n%s", code, out, errOut)
	}
	if b, _ := os.ReadFile(filepath.Join(ws, "main.go")); string(b) != "x := 2\n" {
		t.Fatalf("after attach: content = %q", b)
	}
	e, _, errOut = env("", true)
	if code := run(context.Background(), []string{"attach", "--socket", socket, id}, e); code != 1 || !strings.Contains(errOut.String(), id) {
		t.Errorf("attach to a finished session: code=%d stderr:\n%s", code, errOut)
	}

	os.WriteFile(filepath.Join(ws, "main.go"), []byte("x := 1\n"), 0o644)
	id = detached()
	e, out, errOut = env("", false)
	if code := run(context.Background(), []string{"cancel", "--socket", socket, id}, e); code != 0 {
		t.Fatalf("cancel: %d %s", code, errOut)
	}
	if b, _ := os.ReadFile(filepath.Join(ws, "main.go")); string(b) != "x := 1\n" {
		t.Fatal("cancelled session changed the file")
	}
}
