package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/syhgorath/agatha/internal/mcp/mcptest"
	"github.com/syhgorath/agatha/internal/redact"
)

// writeMCPConfig, sahte sunucuyu (bu test ikilisi) "proje-a" adıyla ws için
// tanımlayan bir yapılandırma yazar.
func writeMCPConfig(t *testing.T, ws string, extra string) string {
	t.Helper()
	cfg := fmt.Sprintf(`{"servers":{"proje-a":{"command":%q,"env":[%q],"workspaces":[%q],"deny":["drop_table"]%s}}}`,
		os.Args[0], mcptest.Env+"=legacy", ws, extra)
	p := filepath.Join(t.TempDir(), "mcp.json")
	if err := os.WriteFile(p, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// mcpLLM, ilk turda verilen aracı çağıran, sonra cevap veren sahte modeldir;
// her isteğin gövdesini kaydeder.
type mcpLLM struct {
	mu       sync.Mutex
	requests []map[string]any
	call     string
}

func (m *mcpLLM) handler(w http.ResponseWriter, r *http.Request) {
	if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
		http.NotFound(w, r) // bağlam penceresi yoklaması vb.
		return
	}
	body, _ := io.ReadAll(r.Body)
	var req map[string]any
	json.Unmarshal(body, &req)
	m.mu.Lock()
	m.requests = append(m.requests, req)
	n := len(m.requests)
	m.mu.Unlock()
	if n == 1 && m.call != "" {
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{
			"role": "assistant", "content": "", "tool_calls": []any{map[string]any{
				"id": "c1", "type": "function", "function": map[string]any{"name": m.call, "arguments": `{}`}}}}}}})
		return
	}
	w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"bitti"}}]}`))
}

func (m *mcpLLM) toolNames(i int) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var names []string
	tools, _ := m.requests[i]["tools"].([]any)
	for _, t := range tools {
		fn := t.(map[string]any)["function"].(map[string]any)
		names = append(names, fn["name"].(string))
	}
	return names
}

func (m *mcpLLM) raw(i int) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, _ := json.Marshal(m.requests[i])
	return string(data)
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// TestE08MCPToolPermissionAndRedaction: E08 — ajan harici MCP aracını
// keşfeder, çağrı `mcp:<sunucu>:<araç>` anahtarıyla onaya düşer, çıktıdaki
// sır modele ve audit loga redakte edilerek gider.
func TestE08MCPToolPermissionAndRedaction(t *testing.T) {
	for _, tc := range []struct {
		name, answer string
		wantRun      bool
	}{
		{"approved", "a\n", true},
		{"denied", "d\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ws := t.TempDir()
			llm := &mcpLLM{call: "mcp__proje-a__leak"}
			srv := httptest.NewServer(http.HandlerFunc(llm.handler))
			defer srv.Close()
			auditPath := filepath.Join(t.TempDir(), "audit.jsonl")

			e, out, errOut := env(tc.answer, true)
			code := run(context.Background(), []string{"--ollama-url", srv.URL, "--workspace", ws, "--audit-log", auditPath,
				"--mcp-config", writeMCPConfig(t, ws, ""), "anahtarı getir"}, e)
			if code != 0 {
				t.Fatalf("exit %d: %s", code, errOut)
			}
			if out.String() != "bitti\n" {
				t.Fatalf("stdout = %q", out)
			}

			// Keşif: araç modele sunuldu, açıklaması dış kaynak olarak işaretli ve redakte.
			if !contains(llm.toolNames(0), "mcp__proje-a__leak") {
				t.Fatalf("MCP tool not offered to the model: %v", llm.toolNames(0))
			}
			if !contains(llm.toolNames(0), "mcp__proje-a__echo") || contains(llm.toolNames(0), "mcp__proje-a__drop_table") {
				t.Fatalf("tools = %v", llm.toolNames(0))
			}
			if strings.Contains(llm.raw(0), mcptest.Secret) {
				t.Fatal("secret from a tool description reached the model")
			}

			// İzin: onay kartı mcp:<sunucu>:<araç> anahtarını gösterir.
			if !strings.Contains(errOut.String(), "mcp:proje-a:leak") {
				t.Fatalf("approval card does not name mcp:proje-a:leak:\n%s", errOut)
			}

			// Redaksiyon: araç çıktısındaki sır modele gitmez.
			second := llm.raw(1)
			if strings.Contains(second, mcptest.Secret) {
				t.Fatal("secret from MCP tool output reached the model")
			}
			ran := strings.Contains(second, "the key is "+redact.Replacement)
			if ran != tc.wantRun {
				t.Fatalf("tool ran = %v, want %v; request:\n%s", ran, tc.wantRun, second)
			}

			data, err := os.ReadFile(auditPath)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), mcptest.Secret) {
				t.Fatal("secret written to the audit log")
			}
			found := false
			sc := bufio.NewScanner(strings.NewReader(string(data)))
			for sc.Scan() {
				var rec map[string]any
				json.Unmarshal(sc.Bytes(), &rec)
				if rec["event"] == "tool_call" && rec["tool"] == "mcp__proje-a__leak" {
					found = true
					if tc.wantRun && rec["redactions"] == nil {
						t.Errorf("audit record does not count the redaction: %v", rec)
					}
				}
			}
			if !found {
				t.Fatalf("no tool_call audit record for the MCP tool:\n%s", data)
			}
		})
	}
}

// Allow listesindeki araç onay sormadan çalışır; başka workspace'te sunucu açılmaz.
func TestMCPAllowListAndWorkspaceScope(t *testing.T) {
	ws := t.TempDir()
	cfg := writeMCPConfig(t, ws, `,"allow":["leak"]`)

	llm := &mcpLLM{call: "mcp__proje-a__leak"}
	srv := httptest.NewServer(http.HandlerFunc(llm.handler))
	defer srv.Close()
	e, _, errOut := env("", true)
	if code := run(context.Background(), []string{"--ollama-url", srv.URL, "--workspace", ws, "--audit-log", "",
		"--mcp-config", cfg, "x"}, e); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if strings.Contains(errOut.String(), "ONAY GEREKİYOR") {
		t.Fatalf("allow-listed tool asked for approval:\n%s", errOut)
	}
	if !strings.Contains(llm.raw(1), "the key is "+redact.Replacement) {
		t.Fatalf("allow-listed tool did not run: %s", llm.raw(1))
	}

	other := &mcpLLM{}
	srv2 := httptest.NewServer(http.HandlerFunc(other.handler))
	defer srv2.Close()
	e, _, errOut = env("", false)
	if code := run(context.Background(), []string{"--ollama-url", srv2.URL, "--workspace", t.TempDir(), "--audit-log", "",
		"--mcp-config", cfg, "x"}, e); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	for _, n := range other.toolNames(0) {
		if strings.HasPrefix(n, "mcp__") {
			t.Fatalf("MCP server opened outside its workspace: %v", other.toolNames(0))
		}
	}
}

func TestMCPInsecureConfigRefused(t *testing.T) {
	ws := t.TempDir()
	cfg := writeMCPConfig(t, ws, "")
	if err := os.Chmod(cfg, 0o666); err != nil {
		t.Fatal(err)
	}
	e, _, errOut := env("", false)
	if code := run(context.Background(), []string{"--workspace", ws, "--mcp-config", cfg, "x"}, e); code != 1 {
		t.Fatalf("exit %d, want 1: %s", code, errOut)
	}
	if !strings.Contains(errOut.String(), "chmod 600") {
		t.Fatalf("stderr = %s", errOut)
	}
}

func TestMCPListCommand(t *testing.T) {
	ws := t.TempDir()
	cfg := writeMCPConfig(t, ws, `,"allow":["echo"]`)
	e, out, errOut := env("", false)
	if code := run(context.Background(), []string{"mcp", "--workspace", ws, "--mcp-config", cfg, "list"}, e); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	s := out.String()
	for _, want := range []string{"proje-a (protokol 2025-11-25)", "mcp:proje-a:echo", "onaysız (allow)", "mcp:proje-a:leak", "her çağrıda onay"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	if strings.Contains(s, "drop_table") {
		t.Error("denied tool listed")
	}
}
