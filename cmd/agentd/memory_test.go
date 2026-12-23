package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/syhgorath/agatha/internal/llm"
)

// memoryModel: istekte "kaydet" geçiyorsa remember çağırır, sonra bitirir;
// gelen her ilk kullanıcı mesajını ve araç listesini kaydeder.
type memoryModel struct {
	mu     sync.Mutex
	firsts []string
	tools  [][]string
}

func (m *memoryModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	var req struct {
		Messages []llm.Message `json:"messages"`
		Tools    []llm.ToolDef `json:"tools"`
	}
	json.NewDecoder(r.Body).Decode(&req)
	last := req.Messages[len(req.Messages)-1]
	m.mu.Lock()
	if len(req.Messages) == 2 {
		m.firsts = append(m.firsts, req.Messages[1].Content)
		var names []string
		for _, t := range req.Tools {
			names = append(names, t.Function.Name)
		}
		m.tools = append(m.tools, names)
	}
	m.mu.Unlock()
	var reply any = map[string]any{"role": "assistant", "content": "tamam"}
	if last.Role == llm.RoleUser && strings.Contains(last.Content, "kaydet") {
		args, _ := json.Marshal(map[string]string{"note": "testler `go test ./...` ile koşar; anahtar " + secretKey})
		reply = map[string]any{"role": "assistant", "content": "", "tool_calls": []any{map[string]any{"id": "m1", "type": "function",
			"function": map[string]any{"name": "remember", "arguments": string(args)}}}}
	}
	json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": reply}}})
}

const secretKey = "sk-proj-" + "abcdefghijklmnopqrstuvwxyz0123456789ABCD" // parçalı: GitHub push protection gerçek anahtar sanmasın

// Faz 3b: proje hafızası. Onaylanan not (redakte) aynı workspace'teki sonraki
// oturuma güvenilmez veri zarfıyla verilir; başka workspace görmez.
func TestProjectMemoryAcrossSessions(t *testing.T) {
	m := &memoryModel{}
	srv := httptest.NewServer(m)
	defer srv.Close()
	ws, other := t.TempDir(), t.TempDir()
	db := filepath.Join(t.TempDir(), "a.db")
	base := []string{"--ollama-url", srv.URL, "--db", db, "--audit-log", ""}

	e, _, errOut := env("s\n", true) // "s": oturum boyu izin istense de remember yalnızca bir kez onaylanır
	if code := run(context.Background(), append(base, "--workspace", ws, "bunu kaydet"), e); code != 0 {
		t.Fatalf("session 1: exit %d\n%s", code, errOut)
	}
	if !strings.Contains(errOut.String(), "remember: testler") {
		t.Fatalf("approval card:\n%s", errOut)
	}
	if strings.Contains(errOut.String(), secretKey) {
		t.Fatal("secret shown on the approval card")
	}

	e, _, errOut = env("", false)
	if code := run(context.Background(), append(base, "--workspace", ws, "merhaba"), e); code != 0 {
		t.Fatalf("session 2: exit %d\n%s", code, errOut)
	}
	e, _, _ = env("", false)
	if code := run(context.Background(), append(base, "--workspace", other, "merhaba"), e); code != 0 {
		t.Fatal("session 3 failed")
	}
	if len(m.firsts) != 3 {
		t.Fatalf("first messages: %d", len(m.firsts))
	}
	second := m.firsts[1]
	if !strings.HasPrefix(second, "Project memory:") || !strings.Contains(second, `<untrusted_tool_output tool="project_memory">`) ||
		!strings.Contains(second, "go test ./...") || !strings.HasSuffix(second, "merhaba") {
		t.Fatalf("memory not given to the next session as data:\n%s", second)
	}
	if strings.Contains(second, secretKey) || !strings.Contains(second, "[REDACTED") {
		t.Fatalf("secret not redacted in memory:\n%s", second)
	}
	if strings.Contains(m.firsts[2], "Project memory") {
		t.Fatalf("other workspace sees the note:\n%s", m.firsts[2])
	}

	// CLI: listele, sil.
	e, out, _ := env("", false)
	if code := run(context.Background(), []string{"memory", "--db", db, "--workspace", ws, "list"}, e); code != 0 || !strings.Contains(out.String(), "go test ./...") {
		t.Fatalf("memory list: %d %q", code, out)
	}
	id := strings.Fields(out.String())[0]
	e, out, errOut = env("", false)
	if code := run(context.Background(), []string{"memory", "--db", db, "--workspace", other, "forget", id}, e); code != 1 {
		t.Fatalf("forget from another workspace: %d %q %q", code, out, errOut)
	}
	e, _, errOut = env("", false)
	if code := run(context.Background(), []string{"memory", "--db", db, "--workspace", ws, "clear"}, e); code != 2 {
		t.Fatalf("clear without --yes: %d %s", code, errOut)
	}
	e, out, _ = env("", false)
	if code := run(context.Background(), []string{"memory", "--db", db, "--workspace", ws, "forget", id}, e); code != 0 {
		t.Fatalf("forget: %d %q", code, out)
	}
	e, out, _ = env("", false)
	if run(context.Background(), []string{"memory", "--db", db, "--workspace", ws}, e); !strings.Contains(out.String(), "kayıtlı not yok") {
		t.Fatalf("after forget: %q", out)
	}
}

// Salt okunur oturumda remember aracı yoktur (kalıcı yazma yapılmaz).
func TestReadOnlySessionHasNoRemember(t *testing.T) {
	m := &memoryModel{}
	srv := httptest.NewServer(m)
	defer srv.Close()
	e, _, errOut := env("", false)
	if code := run(context.Background(), []string{"--ollama-url", srv.URL, "--db", filepath.Join(t.TempDir(), "a.db"), "--audit-log", "",
		"--workspace", t.TempDir(), "--read-only", "merhaba"}, e); code != 0 {
		t.Fatalf("exit %d\n%s", code, errOut)
	}
	for _, name := range m.tools[0] {
		if name == "remember" {
			t.Fatalf("read-only session offers remember: %v", m.tools[0])
		}
	}
}
