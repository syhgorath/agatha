package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/proc"
	"github.com/syhgorath/agatha/internal/store"
)

// planServer, planı yazan ve her görevde kendi dosyasını düzelten sahte modeldir.
func planServer(t *testing.T) string {
	t.Helper()
	file := regexp.MustCompile(`(?m)^DOSYA (\S+)$`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		var req struct{ Messages []llm.Message }
		json.NewDecoder(r.Body).Decode(&req)
		msg := llm.Message{Role: llm.RoleAssistant}
		planning := strings.Contains(req.Messages[0].Content, "planning agent")
		if planning && len(req.Messages) == 2 {
			msg.ToolCalls = []llm.ToolCall{{ID: "c1", Type: "function", Function: llm.FunctionCall{Name: "list_dir", Arguments: `{"path":"."}`}}}
		} else if planning {
			msg.Content = `{"goal":"iki dosyayı düzelt","tasks":[
				{"id":"t1","module":"a","title":"a düzelt","description":"DOSYA a.txt","done_when":["yeni yazar"],"depends_on":[],"changes_code":true},
				{"id":"t2","module":"b","title":"b düzelt","description":"DOSYA b.txt","depends_on":[],"changes_code":true},
				{"id":"t3","module":"b","title":"c düzelt","description":"DOSYA c.txt","depends_on":["t1"],"changes_code":true}]}`
		} else if n := len(req.Messages); n <= 4 { // önce okur, sonra düzeltir
			name := file.FindStringSubmatch(req.Messages[1].Content)[1]
			tool, args := "read_file", map[string]string{"path": name}
			if n == 4 {
				tool, args["old_text"], args["new_text"] = "edit_file", "yeni", "yeniyeni"
				if strings.Contains(req.Messages[3].Content, "eski") {
					args["old_text"], args["new_text"] = "eski", "yeni"
				}
			}
			raw, _ := json.Marshal(args)
			msg.ToolCalls = []llm.ToolCall{{ID: "c1", Type: "function", Function: llm.FunctionCall{Name: tool, Arguments: string(raw)}}}
		} else {
			msg.Content = "- düzeltildi"
		}
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": msg}}})
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// E09: iki bağımsız görev ayrı worktree'lerde çakışmadan kodlar, bağımlısı
// sonra çalışır; üst görev değişince alt görev STALE olur ve onay ister.
func TestE09PlanParallelWorktreesAndStale(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	ws, dir := t.TempDir(), t.TempDir()
	for _, n := range []string{"a", "b", "c"} {
		os.WriteFile(filepath.Join(ws, n+".txt"), []byte("eski\n"), 0o644)
	}
	if out, err := exec.Command("git", "-C", ws, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	url := planServer(t)
	plan := func(stdin string, want int, args ...string) (string, string) {
		t.Helper()
		e, out, errOut := env(stdin, stdin != "")
		base := []string{"plan", "--ollama-url", url, "--workspace", ws, "--db", filepath.Join(dir, "a.db"), "--audit-log", "", "--log-dir", dir}
		if code := run(context.Background(), append(base, args...), e); code != want {
			t.Fatalf("plan %v: exit %d, want %d\n%s\n%s", args, code, want, out, errOut)
		}
		return out.String(), errOut.String()
	}
	files := func() string {
		var s string
		for _, n := range []string{"a", "b", "c"} {
			b, _ := os.ReadFile(filepath.Join(ws, n+".txt"))
			s += strings.TrimSpace(string(b)) + " "
		}
		return s
	}
	count := func(out, status string, want int) {
		t.Helper()
		if n := strings.Count(out, "  ["+status+"] "); n != want {
			t.Fatalf("%d %s tasks, want %d:\n%s", n, status, want, out)
		}
	}

	out, _ := plan("", 0, "new", "dosyaları", "düzelt")
	count(out, "DRAFT", 3)
	// Onaysız plan çalışmaz.
	if _, errOut := plan("a\na\na\n", 1, "run"); files() != "eski eski eski " || !strings.Contains(errOut, "plan approve") {
		t.Fatalf("an unapproved plan ran: %s\n%s", files(), errOut)
	}
	out, _ = plan("", 0, "approve")
	if count(out, "LOCKED", 2); !strings.Contains(out, "[LOCKED, bekliyor: t1] t3") {
		t.Fatalf("plan:\n%s", out)
	}
	// Reddedilen görevler bir sonraki koşuda yeniden denenir.
	out, _ = plan("d\nd\n", 1, "run")
	if count(out, "FAILED", 2); files() != "eski eski eski " {
		t.Fatalf("a rejected change reached the workspace: %s", files())
	}
	out, errOut := plan("a\na\na\n", 0, "run")
	if count(out, "DONE", 3); files() != "yeni yeni yeni " || strings.Count(errOut, "ONAY GEREKİYOR") != 3 || !strings.Contains(errOut, "birleşik hali test edilmedi") {
		t.Fatalf("files = %s\n%s", files(), errOut)
	}
	if _, err := os.Stat(filepath.Join(ws, ".agent-worktrees")); !os.IsNotExist(err) {
		t.Error("worktree left behind")
	}

	// Üst görev değişir: bağımlısı STALE, bağımsız olan DONE kalır.
	out, _ = plan("", 0, "edit", "t1", "DOSYA a.txt")
	count(out, "DRAFT", 1)
	count(out, "STALE", 1)
	count(out, "DONE", 1)
	plan("", 0, "approve", "t1")
	if out, _ = plan("a\n", 1, "run"); files() != "yeniyeni yeni yeni " {
		t.Fatalf("files = %s", files())
	}
	count(out, "DONE", 2)
	count(out, "STALE", 1)

	if out, _ = plan("", 0, "list"); !strings.Contains(out, "2/3 bitti  dosyaları düzelt") {
		t.Fatalf("list = %q", out)
	}
	if out, _ = plan("", 0, "done", "t3"); !strings.Contains(out, "elle bitmiş") {
		t.Fatalf("done:\n%s", out)
	}
	plan("", 1, "remove", "t1")
	plan("", 2, "edit", "t1")
	plan("", 2, "bilinmeyen")
}

// Başka bir süreçte çalışan plana dokunulmaz; çökmüş bir koşudan kalan
// BUILDING görev yeniden çalıştırılabilir.
func TestPlanOwnership(t *testing.T) {
	ws, db := t.TempDir(), filepath.Join(t.TempDir(), "a.db")
	url := planServer(t)
	base := []string{"plan", "--ollama-url", url, "--workspace", ws, "--db", db, "--audit-log", ""}
	do := func(args ...string) (int, string) {
		e, out, errOut := env("", false)
		return run(context.Background(), append(base[:len(base):len(base)], args...), e), out.String() + errOut.String()
	}
	if code, out := do("new", "x"); code != 0 {
		t.Fatal(out)
	}
	// Komut satırında yazılan sır da veritabanına girmez.
	if code, out := do("edit", "t2", "DOSYA b.txt "+fakeSecret); code != 0 || strings.Contains(out, "AAAA") {
		t.Fatalf("code=%d\n%s", code, out)
	}
	do("approve")
	set := func(pid int) {
		st, err := store.Open(context.Background(), db)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		r, err := st.LoadPlan(context.Background(), ws, "")
		if err != nil {
			t.Fatal(err)
		}
		r.OwnerPID = pid
		r.OwnerStarted, _ = proc.StartTime(pid)
		r.Plan.Node("t1").Status = "BUILDING"
		if err := st.SavePlan(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}
	set(os.Getpid())
	for _, args := range [][]string{{"run"}, {"edit", "t2", "y"}, {"approve"}} {
		if code, out := do(args...); code != 1 || !strings.Contains(out, "şu anda çalışıyor") {
			t.Fatalf("%v: code=%d\n%s", args, code, out)
		}
	}
	set(1 << 30) // böyle bir süreç yok
	if code, out := do("approve"); code != 0 || !strings.Contains(out, "[LOCKED] t1") {
		t.Fatalf("code=%d\n%s", code, out)
	}
	// Git deposu yoksa kod değiştiren görev hiç başlatılmaz.
	if code, out := do("run"); code != 1 || !strings.Contains(out, "git init") || strings.Contains(out, "FAILED") {
		t.Fatalf("code=%d\n%s", code, out)
	}
}

// Token sınırına takılan görevde kullanıcıya ayar söylenir; ayar plan
// görevine gerçekten ulaşır ve yükseltilince aynı plan biter.
func TestPlanSubAgentTokens(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	ws, dir := t.TempDir(), t.TempDir()
	for _, n := range []string{"a", "b", "c"} {
		if err := os.WriteFile(filepath.Join(ws, n+".txt"), []byte("eski\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "ilk"}} {
		if out, err := exec.Command("git", append([]string{"-C", ws}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	url := planServer(t)
	do := func(args ...string) (int, string) {
		e, out, errOut := env(strings.Repeat("a\n", 10), true)
		code := run(context.Background(), append([]string{"plan", "--ollama-url", url, "--workspace", ws,
			"--db", filepath.Join(dir, "a.db"), "--audit-log", "", "--log-dir", filepath.Join(dir, "logs")}, args...), e)
		return code, out.String() + errOut.String()
	}
	if code, out := do("new", "x", "--subagent-tokens", "100"); code != 2 || !strings.Contains(out, "en az 3000") {
		t.Fatalf("code=%d\n%s", code, out)
	}
	do("new", "x")
	do("approve")
	code, out := do("run", "--subagent-tokens", "3000")
	if code != 1 || !strings.Contains(out, "budget is 3000") || !strings.Contains(out, "--subagent-tokens 6000 --token-budget 400000") {
		t.Fatalf("code=%d\n%s", code, out)
	}
	if code, out := do("run"); code != 0 || strings.Contains(out, "Token sınırına") {
		t.Fatalf("code=%d\n%s", code, out)
	}
}

// Model aynı dosyada dönüp durursa görev erken biter ve kullanıcıya sınırı
// yükseltmesi değil, görevi ya da modeli değiştirmesi söylenir.
func TestPlanStopsWhenTheModelIsStuck(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	ws, dir := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "a.txt"), []byte("eski\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", ws, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages []llm.Message }
		json.NewDecoder(r.Body).Decode(&req)
		msg := llm.Message{Role: llm.RoleAssistant}
		if strings.Contains(req.Messages[0].Content, "planning agent") {
			msg.Content = `{"goal":"h","tasks":[{"id":"t1","title":"a","description":"a.txt","role":"backend"}]}`
			if len(req.Messages) == 2 {
				msg.Content, msg.ToolCalls = "", []llm.ToolCall{{ID: "c", Type: "function", Function: llm.FunctionCall{Name: "list_dir", Arguments: `{"path":"."}`}}}
			}
		} else {
			n++
			msg.ToolCalls = []llm.ToolCall{{ID: "c", Type: "function", Function: llm.FunctionCall{Name: "edit_file",
				Arguments: `{"path":"a.txt","old_text":"yok` + strings.Repeat("x", n) + `","new_text":"y"}`}}}
		}
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": msg}}})
	}))
	defer srv.Close()
	do := func(args ...string) (int, string) {
		e, out, errOut := env("", false)
		code := run(context.Background(), append([]string{"plan", "--ollama-url", srv.URL, "--workspace", ws,
			"--db", filepath.Join(dir, "a.db"), "--audit-log", "", "--log-dir", filepath.Join(dir, "logs")}, args...), e)
		return code, out.String() + errOut.String()
	}
	do("new", "x")
	do("approve")
	code, out := do("run")
	if code != 1 || n != 4 || !strings.Contains(out, "4 edits of a.txt failed") || !strings.Contains(out, "sınırı yükseltmek büyük olasılıkla işe yaramaz") {
		t.Fatalf("code=%d n=%d\n%s", code, n, out)
	}
}
