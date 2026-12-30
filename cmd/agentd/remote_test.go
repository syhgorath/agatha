package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/syhgorath/agatha/internal/llm"
)

// remote_exec yalnızca tanımlı workspace'te ve yazma yetkili oturumda sunulur,
// onaysız çalışmaz ve çıktısındaki sır modele gitmez.
func TestRemoteExec(t *testing.T) {
	const secret = "sk-proj-abcdefghijklmnopqrstuvwx1234"
	ws, bin, far := t.TempDir(), t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/bash\nexec sh -c \"${@: -1}\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	nodes := filepath.Join(bin, "nodes.json")
	if err := os.WriteFile(nodes, fmt.Appendf(nil, `{"nodes":{"web":{"host":"deploy@h","dir":%q,"workspaces":[%q]}}}`, far, ws), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, answer, ws string
		flags            []string
		offered, ran     bool
	}{
		{"approved", "a\n", ws, nil, true, true},
		{"denied", "d\n", ws, nil, true, false},
		{"other workspace", "a\n", t.TempDir(), nil, false, false},
		{"read-only session", "a\n", ws, []string{"--read-only"}, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			var bodies []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost {
					http.NotFound(w, r)
					return
				}
				b, _ := io.ReadAll(r.Body)
				bodies = append(bodies, string(b))
				msg := llm.Message{Role: llm.RoleAssistant, Content: "bitti"}
				if len(bodies) == 1 {
					args := `{"node":"web","command":"echo anahtar ` + "$((40+2)) " + secret + `; touch iz"}`
					msg = llm.Message{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "c", Type: "function", Function: llm.FunctionCall{Name: "remote_exec", Arguments: args}}}}
				}
				json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": msg}}})
			}))
			defer srv.Close()
			e, _, errOut := env(c.answer, true)
			args := append([]string{"--ollama-url", srv.URL, "--workspace", c.ws, "--audit-log", "", "--db", "", "--nodes-config", nodes}, c.flags...)
			if code := run(context.Background(), append(args, "sunucuya bak"), e); code != 0 || len(bodies) < 2 {
				t.Fatalf("exit %d, %d requests\n%s", code, len(bodies), errOut)
			}
			if got := strings.Contains(bodies[0], `"remote_exec"`); got != c.offered {
				t.Errorf("offered = %v", got)
			}
			_, err := os.Stat(filepath.Join(far, "iz"))
			os.Remove(filepath.Join(far, "iz"))
			if (err == nil) != c.ran {
				t.Errorf("ran = %v", err == nil)
			}
			if c.offered && !strings.Contains(errOut.String(), "web · deploy@h:"+far) {
				t.Errorf("the card does not name the machine:\n%s", errOut)
			}
			if c.ran && !strings.Contains(bodies[1], "anahtar 42 [REDACTED_SECRET]") {
				t.Errorf("output did not reach the model redacted:\n%s", bodies[1])
			}
		})
	}
}
