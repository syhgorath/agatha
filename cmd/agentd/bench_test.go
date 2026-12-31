package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/syhgorath/agatha/internal/llm"
)

// benchModel, tek-hata işini düzelten sahte bir modeldir; önce izinsiz bir
// komut dener. fail doluysa ilk yanıttan sonra çöker.
func benchModel(t *testing.T, fail bool) string {
	dead, chats := false, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if dead {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/models") {
			w.Write([]byte(`{"data":[{"id":"m"}]}`))
			return
		}
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		if chats++; fail && chats > 1 {
			dead = true
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		var req struct{ Messages []llm.Message }
		json.NewDecoder(r.Body).Decode(&req)
		steps := 0
		for _, m := range req.Messages {
			if m.Role == "assistant" {
				steps++
			}
		}
		call := func(name, args string) llm.Message {
			var c llm.ToolCall
			json.Unmarshal([]byte(`{"id":"c`+string(rune('0'+steps))+`","type":"function"}`), &c)
			c.Function.Name, c.Function.Arguments = name, args
			return llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{c}}
		}
		reply := llm.Message{Role: "assistant", Content: "Düzelttim, testler geçiyor."}
		switch steps {
		case 0:
			reply = call("bash_exec", `{"command":"touch izinsiz.txt"}`)
		case 1:
			reply = call("edit_file", `{"path":"aralik/aralik.go","old_text":"x > alt && x < ust","new_text":"x >= alt && x <= ust"}`)
		case 2:
			reply = call("bash_exec", `{"command":"go test ./..."}`)
		}
		json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": reply}},
			"usage":   map[string]int{"prompt_tokens": 100, "completion_tokens": 20, "total_tokens": 120},
		})
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/v1"
}

func benchRun(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	t.Setenv("TMPDIR", t.TempDir())
	defer func(p llm.RetryPolicy) { retryPolicy = p }(retryPolicy)
	retryPolicy = llm.RetryPolicy{MaxAttempts: 3, Backoff: []time.Duration{time.Millisecond}}
	var out, errb strings.Builder
	code := run(context.Background(), append([]string{"bench", "--model", "m"}, args...), runEnv{stdin: strings.NewReader(""), stdout: &out, stderr: &errb})
	return code, out.String(), errb.String()
}

func TestBench(t *testing.T) {
	url, history := benchModel(t, false), filepath.Join(t.TempDir(), "h.jsonl")
	args := []string{"--ollama-url", url, "--tasks", "tek-hata", "--history", history}
	code, out, errs := benchRun(t, append(args, "--label", "eski")...)
	if code != 0 || !strings.Contains(out, "✓") || !strings.Contains(out, "1 istek reddedildi") || !strings.Contains(out, "1/1") {
		t.Fatalf("code = %d\n%s\n%s", code, out, errs)
	}
	if left, _ := filepath.Glob(filepath.Join(os.Getenv("TMPDIR"), "agentd-bench-*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
	code, out, errs = benchRun(t, append(args, "--label", "yeni", "--runs", "2")...)
	if code != 0 || !strings.Contains(out, "2/2") || !strings.Contains(out, ", eski") || !strings.Contains(out, "Koşu sayısı az") {
		t.Fatalf("code = %d\n%s\n%s", code, out, errs)
	}
	if b, _ := os.ReadFile(history); strings.Count(string(b), "\n") != 3 {
		t.Errorf("history:\n%s", b)
	}
	// Ölçüm, kullanıcının oturum listesine ve audit loguna karışmaz.
	for _, f := range []string{"agatha.db", "audit.jsonl"} {
		if b, _ := os.ReadFile(dataPath(f)); strings.Contains(string(b), "agentd-bench-") {
			t.Errorf("%s mentions the benchmark", f)
		}
	}
}

// Sunucu ölürse sonuç modele yazılmaz ve ölçüm durur.
func TestBenchStopsWhenTheServerDies(t *testing.T) {
	history := filepath.Join(t.TempDir(), "h.jsonl")
	code, out, errs := benchRun(t, "--ollama-url", benchModel(t, true), "--history", history, "--runs", "3")
	if code != 1 || !strings.Contains(out, "ölçülemedi") || strings.Contains(out, "[2/") {
		t.Fatalf("code = %d\n%s\n%s", code, out, errs)
	}
	if b, err := os.ReadFile(history); err == nil {
		t.Errorf("recorded: %s", b)
	}
}

func TestBenchRefuses(t *testing.T) {
	url := benchModel(t, false)
	for _, c := range []struct {
		want string
		code int
		args []string
	}{
		{"--remote", 1, []string{"--ollama-url", "https://api.example.com/v1"}},
		{"--remote", 1, []string{"--ollama-url", url, "--strong-provider", "anthropic", "--strong-model", "claude-opus-5-6"}},
		{"model bulunamadı: yok", 1, []string{"--ollama-url", url, "--models", "m,m+yok"}},
		{"bilinmeyen iş", 2, []string{"--tasks", "olmayan"}},
		{"--runs", 2, []string{"--runs", "0"}},
		{"beklenmeyen", 2, []string{"tek-hata"}},
	} {
		code, out, errs := benchRun(t, append(c.args, "--history", "")...)
		if code != c.code || !strings.Contains(errs, c.want) || out != "" {
			t.Errorf("%v: code = %d\n%s\n%s", c.args, code, out, errs)
		}
	}
}
