package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/syhgorath/agatha/internal/daemon"
	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/security"
)

// Arka planda başlatılan sunucu oturumla birlikte kapanır ve salt okunur
// oturuma hiç önerilmez.
func TestBackgroundJobEndsWithTheSession(t *testing.T) {
	offered := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []llm.Message `json:"messages"`
			Tools    []llm.ToolDef `json:"tools"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		for _, d := range req.Tools {
			offered = offered || d.Function.Name == "background_job"
		}
		reply := map[string]any{"role": "assistant", "content": "bitti"}
		if offered && req.Messages[len(req.Messages)-1].Role == llm.RoleUser {
			args, _ := json.Marshal(map[string]any{"command": "sh -c 'sleep 60 & echo $! > pid; wait'", "background": true})
			reply = map[string]any{"role": "assistant", "content": "", "tool_calls": []any{map[string]any{"id": "c", "type": "function",
				"function": map[string]any{"name": "bash_exec", "arguments": string(args)}}}}
		}
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": reply}}})
	}))
	defer srv.Close()
	ws := t.TempDir()
	flags := []string{"--ollama-url", srv.URL, "--workspace", ws, "--db", "", "--audit-log", "", "--log-dir", t.TempDir()}
	e, _, errOut := env("", false)
	if code := run(context.Background(), append(flags, "--read-only", "x"), e); code != 0 || offered {
		t.Fatalf("read-only: exit %d offered %v\n%s", code, offered, errOut)
	}
	e, _, errOut = env("a\n", true)
	if code := run(context.Background(), append(flags, "sunucuyu başlat"), e); code != 0 {
		t.Fatalf("exit %d\n%s", code, errOut)
	}
	b, err := os.ReadFile(filepath.Join(ws, "pid"))
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid == 0 {
		t.Fatalf("job did not run: %v\n%s", err, errOut)
	}
	for range 100 {
		if syscall.Kill(pid, 0) != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	syscall.Kill(pid, syscall.SIGKILL)
	t.Errorf("process %d outlived the session", pid)
}

// Daemon'daki oturumun işi istemciye maskelenmiş olarak bildirilir, istemci
// onu oturumu kesmeden durdurabilir.
func TestStopJobInTheDaemon(t *testing.T) {
	release := make(chan struct{})
	secret := "sk-" + strings.Repeat("a1", 15)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []llm.Message `json:"messages"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		reply := map[string]any{"role": "assistant", "content": "bitti"}
		if req.Messages[len(req.Messages)-1].Role == llm.RoleUser {
			args, _ := json.Marshal(map[string]any{"command": "KEY=" + secret + "; echo $$ > pid; exec sleep 60", "background": true})
			reply = map[string]any{"role": "assistant", "content": "", "tool_calls": []any{map[string]any{"id": "c", "type": "function",
				"function": map[string]any{"name": "bash_exec", "arguments": string(args)}}}}
		} else {
			<-release // iş durdurulana kadar oturum sürsün
		}
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": reply}}})
	}))
	defer srv.Close()
	dir, _ := os.MkdirTemp("/tmp", "agd")
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "s")
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan int, 1)
	go func() {
		served <- run(ctx, []string{"serve", "--socket", socket, "--ollama-url", srv.URL, "--audit-log", "", "--log-dir", dir, "--db", filepath.Join(dir, "a.db")},
			runEnv{stdin: strings.NewReader(""), stdout: io.Discard, stderr: io.Discard})
	}()
	defer func() { cancel(); <-served }()
	var c *daemon.Client
	for deadline := time.Now().Add(5 * time.Second); c == nil; time.Sleep(10 * time.Millisecond) {
		if c, _ = daemon.Dial(socket); c == nil && time.Now().After(deadline) {
			t.Fatal("daemon did not start")
		}
	}
	defer c.Close()
	watchdog := time.AfterFunc(20*time.Second, func() { c.Close() })
	defer watchdog.Stop()
	ws := t.TempDir()
	c.Send(daemon.Message{Type: daemon.TypeStart, Prompt: "sunucuyu başlat", Workspace: ws})
	// running, bir sonraki iş listesini ham JSON olarak döner.
	running := func() string {
		t.Helper()
		for {
			m, err := c.Recv()
			if err != nil || m.Type == daemon.TypeError || m.Type == daemon.TypeResult {
				t.Fatalf("no job list: %v %+v", err, m)
			}
			if m.Type == daemon.TypeApprovalRequest {
				c.Send(daemon.Message{Type: daemon.TypeApprove, SessionID: m.SessionID, Responses: []security.Response{{Verdict: security.VerdictApprove}}})
			}
			if m.Event != nil && m.Event.Kind == "JobsChanged" {
				b, _ := json.Marshal(m.Event.Payload)
				return m.SessionID + " " + string(b)
			}
		}
	}
	id, list, _ := strings.Cut(running(), " ")
	if !strings.Contains(list, `"id":1`) || !strings.Contains(list, "sleep 60") || strings.Contains(list, secret) {
		t.Fatalf("job list = %s", list)
	}
	var pid int
	for range 200 {
		b, _ := os.ReadFile(filepath.Join(ws, "pid"))
		if pid, _ = strconv.Atoi(strings.TrimSpace(string(b))); pid != 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if m, err := daemon.Request(socket, daemon.Message{Type: daemon.TypeStopJob, SessionID: id, JobID: 2}); err != nil || m.Code != daemon.ErrCodeNotFound {
		t.Errorf("unknown job = %+v %v", m, err)
	}
	if m, err := daemon.Request(socket, daemon.Message{Type: daemon.TypeStopJob, SessionID: id, JobID: 1}); err != nil || m.Type != daemon.TypeOK {
		t.Fatalf("stop = %+v %v", m, err)
	}
	if pid == 0 || syscall.Kill(pid, 0) == nil {
		t.Errorf("process %d is still running", pid)
	}
	if _, list, _ := strings.Cut(running(), " "); list != `{"running":[]}` {
		t.Errorf("after stop = %s", list)
	}
	close(release)
	for {
		m, err := c.Recv()
		if err != nil || m.Type == daemon.TypeError {
			t.Fatalf("session did not go on: %v %+v", err, m)
		}
		if m.Type == daemon.TypeResult {
			break
		}
	}
}

// Sürdürülen oturumun işleri de durdurulabilmeli.
var _ interface{ StopJob(int) bool } = resumeRunner{}
