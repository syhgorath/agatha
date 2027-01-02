package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/syhgorath/agatha/internal/llm"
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
			args, _ := json.Marshal(map[string]any{"command": "sleep 60 & echo $! > pid; wait", "background": true})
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
