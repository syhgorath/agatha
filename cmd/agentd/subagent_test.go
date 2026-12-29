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
	"testing"

	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/store"
)

// fakeKey, sır taramasına takılmasın diye parçalı yazılmış sahte bir anahtardır.
var fakeKey = "sk-ant-" + strings.Repeat("aB3dE6gH", 6)

// subAgentServer, ana ajan için spawn_subagent, alt ajan için read_file
// çağıran sahte bir modeldir; istekleri sistem mesajından ayırır.
func subAgentServer(t *testing.T, bodies *[]string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		*bodies = append(*bodies, string(body))
		var req struct{ Messages []llm.Message }
		json.Unmarshal(body, &req)
		child := strings.Contains(req.Messages[0].Content, "research sub-agent")
		done := req.Messages[len(req.Messages)-1].Role == llm.RoleTool
		msg := llm.Message{Role: llm.RoleAssistant}
		tool := func(name, args string) {
			msg.ToolCalls = []llm.ToolCall{{ID: "c1", Type: "function", Function: llm.FunctionCall{Name: name, Arguments: args}}}
		}
		switch {
		case child && done:
			msg.Content = "- not.txt:1 konu balıklar, anahtar " + fakeKey
		case child:
			tool("read_file", `{"path":"not.txt"}`)
		case done:
			msg.Content = "Konu balıklar."
		default:
			tool("spawn_subagent", `{"task":"not.txt konusunu bul"}`)
		}
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": msg}}})
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestSubAgentEndToEnd(t *testing.T) {
	var bodies []string
	url := subAgentServer(t, &bodies)
	ws, dir := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(ws, "not.txt"), []byte("AYRINTI balıklar hakkında\n"), 0o644)
	db, auditPath := filepath.Join(dir, "a.db"), filepath.Join(dir, "audit.jsonl")

	e, out, errOut := env("", false)
	code := run(context.Background(), []string{"--ollama-url", url, "--workspace", ws, "--db", db, "--audit-log", auditPath, "--log-dir", dir, "konu ne?"}, e)
	if code != 0 || out.String() != "Konu balıklar.\n" {
		t.Fatalf("code=%d out=%q stderr:\n%s", code, out, errOut)
	}
	if len(bodies) != 4 {
		t.Fatalf("model calls = %d, want 4", len(bodies))
	}
	last := bodies[3]
	if strings.Contains(last, "AYRINTI") || strings.Contains(last, fakeKey) || !strings.Contains(last, "not.txt:1 konu bal") {
		t.Fatalf("main agent got the wrong report:\n%s", last)
	}
	for _, name := range []string{"spawn_subagent", "edit_file", "bash_exec", "remember"} {
		if strings.Contains(bodies[1], `"name":"`+name) {
			t.Errorf("sub-agent was offered %s", name)
		}
	}
	if !strings.Contains(errOut.String(), "alt_ajan=") {
		t.Errorf("sub-agent's calls not marked in the log:\n%s", errOut)
	}

	st, err := store.Open(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	main, _ := st.ListSessions(context.Background(), 0)
	if len(main) != 1 {
		t.Fatalf("listed sessions = %+v, want only the main one", main)
	}
	var id, trace, status string
	var readOnly int
	if err := st.DB().QueryRow(`SELECT id, trace_id, status, read_only FROM sessions WHERE parent_session_id = ?`, main[0].ID).Scan(&id, &trace, &status, &readOnly); err != nil {
		t.Fatal(err)
	}
	if trace != main[0].ID || status != store.StatusCompleted || readOnly != 1 {
		t.Fatalf("sub-agent session: trace=%s status=%s read_only=%d", trace, status, readOnly)
	}
	if msgs, err := st.LoadMessages(context.Background(), id); err != nil || len(msgs) != 0 {
		t.Errorf("sub-agent history stored (%d messages, err %v): it would look resumable", len(msgs), err)
	}
	if a, _ := os.ReadFile(auditPath); !strings.Contains(string(a), `"detail":"parent=`+main[0].ID) {
		t.Errorf("audit does not link the sub-agent:\n%s", a)
	}

	// Kapatılınca araç modele hiç sunulmaz.
	bodies = nil
	e, _, _ = env("", false)
	run(context.Background(), []string{"--ollama-url", url, "--workspace", ws, "--db", db, "--audit-log", "", "--no-subagents", "konu ne?"}, e)
	if len(bodies) == 0 || strings.Contains(bodies[0], `"name":"spawn_subagent"`) {
		t.Error("--no-subagents did not remove the tool")
	}
}
