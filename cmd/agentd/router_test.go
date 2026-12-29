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

	"github.com/syhgorath/agatha/internal/llm"
)

// E10: basit adım yerel modelde kalır, aynı dosyada iki başarısız düzenlemeden
// sonra güçlü modele geçilir ve bütçe ikisi için ortaktır.
func TestHybridRouting(t *testing.T) {
	t.Setenv("GUCLU_KEY", "guclu-anahtar-123456")
	ws, dir := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "a.txt"), []byte("eski\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	serve := func(replies ...llm.Message) (*httptest.Server, *[]string) {
		var seen []string
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				http.NotFound(w, r)
				return
			}
			var req struct{ Model string }
			json.NewDecoder(r.Body).Decode(&req)
			seen = append(seen, req.Model+" "+r.Header.Get("Authorization"))
			json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": replies[min(len(seen), len(replies))-1]}},
				"usage": llm.Usage{PromptTokens: 2990, CompletionTokens: 10, TotalTokens: 3000}})
		})), &seen
	}
	call := func(name, args string) llm.Message {
		return llm.Message{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "c", Type: "function", Function: llm.FunctionCall{Name: name, Arguments: args}}}}
	}
	bad := func(n string) llm.Message {
		return call("edit_file", `{"path":"a.txt","old_text":"yok`+n+`","new_text":"y"}`)
	}
	local, localSeen := serve(bad("1"), bad("2"), llm.Message{Role: llm.RoleAssistant, Content: "yerel cevap"})
	defer local.Close()
	strong, strongSeen := serve(llm.Message{Role: llm.RoleAssistant, Content: "güçlü cevap"})
	defer strong.Close()
	do := func(args ...string) (int, string, string) {
		*localSeen, *strongSeen = nil, nil
		e, out, errOut := env("", false)
		code := run(context.Background(), append([]string{"--workspace", ws, "--ollama-url", local.URL, "--model", "kucuk", "--api-key-env", "",
			"--db", filepath.Join(dir, "a.db"), "--audit-log", filepath.Join(dir, "audit.jsonl"), "--log-dir", ""}, args...), e)
		return code, out.String(), errOut.String()
	}
	two := []string{"--strong-url", strong.URL, "--strong-model", "buyuk", "--strong-api-key-env", "GUCLU_KEY"}

	code, out, errOut := do(append(two, "düzelt")...)
	if code != 0 || !strings.Contains(out, "güçlü cevap") || len(*localSeen) != 2 || len(*strongSeen) != 2 { // ikinci: dosya değişmedi, cevap bir kez sorgulanır
		t.Fatalf("code=%d local=%q strong=%q\n%s%s", code, *localSeen, *strongSeen, out, errOut)
	}
	if (*localSeen)[0] != "kucuk " || (*strongSeen)[0] != "buyuk Bearer guclu-anahtar-123456" {
		t.Errorf("local=%q strong=%q", *localSeen, *strongSeen)
	}
	if !strings.Contains(errOut, "güçlü model seçildi") {
		t.Errorf("the user was not told:\n%s", errOut)
	}
	log, _ := os.ReadFile(filepath.Join(dir, "audit.jsonl"))
	if !strings.Contains(string(log), `"model":"buyuk"`) || !strings.Contains(string(log), "2 failures in a row") {
		t.Errorf("route is not in the audit log:\n%s", log)
	}

	if code, out, _ = do(append(two, "--model-tier", "local", "düzelt")...); code != 0 || !strings.Contains(out, "yerel cevap") || len(*strongSeen) != 0 {
		t.Errorf("locked local: code=%d strong=%q %s", code, *strongSeen, out)
	}
	if code, _, _ = do(append(two, "--tag", "security", "bak")...); code != 0 || len(*localSeen) != 0 {
		t.Errorf("tag: code=%d local=%q", code, *localSeen)
	}
	if code, _, errOut = do(append(two, "--token-budget", "7000", "düzelt")...); code == 0 || len(*strongSeen) != 0 || !strings.Contains(errOut, "budget") {
		t.Errorf("budget: code=%d strong=%q\n%s", code, *strongSeen, errOut)
	}
}

func TestStrongModelFlags(t *testing.T) {
	t.Setenv("BOS_KEY", "")
	for _, c := range []struct{ args, want string }{
		{"--model-tier strong", "--strong-model gerekir"},
		{"--strong-url https://x.example", "--strong-model gerekir"},
		{"--model-tier cloud", "geçersiz model-tier"},
		{"--tag deneme", "geçersiz etiket"},
		{"--strong-model m --strong-url http://x.example/v1", "https"},
		{"--strong-model m --strong-url x.example/v1", "https"},
		{"--strong-model m --strong-url https://x.example --strong-api-key-env BOS_KEY", "BOS_KEY"},
	} {
		e, _, errOut := env("", false)
		if code := run(context.Background(), append(strings.Fields(c.args), "--db", "", "--audit-log", "", "x"), e); code != 2 || !strings.Contains(errOut.String(), c.want) {
			t.Errorf("%s: code=%d %s", c.args, code, errOut)
		}
	}
}

// Plan taslağı ve konsey mimari iştir: aynı sunucudaki güçlü modele, aynı
// anahtarla gider.
func TestPlanAndCouncilUseTheStrongModel(t *testing.T) {
	t.Setenv("ORTAK_KEY", "ortak-anahtar-123456")
	for _, args := range [][]string{{"plan", "new", "bir şey yap"}, {"council", "new", "ne yapalım"}} {
		var seen []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				var req struct{ Model string }
				json.NewDecoder(r.Body).Decode(&req)
				seen = append(seen, req.Model+" "+r.Header.Get("Authorization"))
			}
			http.Error(w, "dur", http.StatusBadRequest)
		}))
		e, _, errOut := env("", false)
		run(context.Background(), append([]string{args[0], "--ollama-url", srv.URL, "--api-key-env", "ORTAK_KEY", "--strong-model", "buyuk", "--workspace", t.TempDir(),
			"--db", filepath.Join(t.TempDir(), "a.db"), "--audit-log", "", "--log-dir", ""}, args[1:]...), e)
		srv.Close()
		if len(seen) == 0 || seen[0] != "buyuk Bearer ortak-anahtar-123456" {
			t.Errorf("%q: %q\n%s", args, seen, errOut)
		}
	}
}
