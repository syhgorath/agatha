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
	"sync/atomic"
	"testing"
	"time"

	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/security"
	"github.com/syhgorath/agatha/internal/tui"
)

func env(stdin string, interactive bool) (runEnv, *bytes.Buffer, *bytes.Buffer) {
	var out, errOut bytes.Buffer
	return runEnv{stdin: strings.NewReader(stdin), stdout: &out, stderr: &errOut, interactive: interactive}, &out, &errOut
}

func TestRunEndToEnd(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"merhaba"}}]}`))
	}))
	defer srv.Close()

	auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
	e, out, errOut := env("", false)
	code := run(context.Background(), []string{"--ollama-url", srv.URL, "--workspace", t.TempDir(), "--api-key-env", "", "--audit-log", auditPath, "selam"}, e)
	if code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, errOut.String())
	}
	if out.String() != "merhaba\n" {
		t.Fatalf("stdout = %q", out.String())
	}
	data, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Count(string(data), "\n"); lines != 3 { // session_start, llm_call, session_end
		t.Fatalf("audit lines = %d:\n%s", lines, data)
	}
}

// TestRunEditWithApproval, onay kartının terminalde sorulduğunu ve yanıta göre
// dosyanın değiştiğini/değişmediğini uçtan uca doğrular.
func TestRunEditWithApproval(t *testing.T) {
	for _, tc := range []struct {
		name, answer string
		interactive  bool
		wantContent  string
	}{
		{"approved", "a\n", true, "x := 2\n"},
		{"denied", "d\n", true, "x := 1\n"},
		{"not a terminal", "", false, "x := 1\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ws := t.TempDir()
			file := filepath.Join(ws, "main.go")
			os.WriteFile(file, []byte("x := 1\n"), 0o644)

			var step atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if step.Add(1) == 1 {
					args, _ := json.Marshal(map[string]string{"path": "main.go", "old_text": "1", "new_text": "2"})
					json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{
						"role": "assistant", "content": "", "tool_calls": []any{map[string]any{
							"id": "c1", "type": "function", "function": map[string]any{"name": "edit_file", "arguments": string(args)}}}}}}})
					return
				}
				w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"bitti"}}]}`))
			}))
			defer srv.Close()

			e, _, errOut := env(tc.answer, tc.interactive)
			code := run(context.Background(), []string{"--ollama-url", srv.URL, "--workspace", ws, "--audit-log", "", "değiştir"}, e)
			if code != 0 {
				t.Fatalf("exit %d: %s", code, errOut)
			}
			if got, _ := os.ReadFile(file); string(got) != tc.wantContent {
				t.Fatalf("content = %q, want %q", got, tc.wantContent)
			}
			if tc.interactive != strings.Contains(errOut.String(), "ONAY GEREKİYOR") {
				t.Fatalf("approval card shown = %v, stderr:\n%s", !tc.interactive, errOut)
			}
		})
	}
}

func TestRunArgs(t *testing.T) {
	defer func(p llm.RetryPolicy) { retryPolicy = p }(retryPolicy)
	retryPolicy = llm.RetryPolicy{MaxAttempts: 3, Backoff: []time.Duration{time.Millisecond}}
	cases := []struct {
		name   string
		args   []string
		code   int
		stdout string
		stderr string
	}{
		{"version", []string{"--version"}, 0, "agentd dev\n", ""},
		{"missing prompt", nil, 2, "", "Kullanım"},
		{"bad log level", []string{"--log-level", "loud", "x"}, 2, "", "geçersiz log seviyesi"},
		{"bad workspace", []string{"--workspace", "/does/not/exist", "x"}, 1, "", "workspace bir dizin değil"},
		{"llm down", []string{"--ollama-url", "http://127.0.0.1:1", "--workspace", ".", "--audit-log", "", "x"}, 1, "", "gave up after 3 attempts"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e, out, errOut := env("", false)
			code := run(context.Background(), c.args, e)
			if code != c.code || out.String() != c.stdout || !strings.Contains(errOut.String(), c.stderr) {
				t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
			}
		})
	}
}

func TestParseAnswer(t *testing.T) {
	A, D, S := security.VerdictApprove, security.VerdictDeny, security.VerdictSessionAllow
	plain := security.ApprovalRequest{Summary: "edit_file x"}
	cmd := security.ApprovalRequest{Summary: "bash_exec: go test", EditValue: "go test ./..."}
	cases := []struct {
		in      string
		reqs    []security.ApprovalRequest
		want    []security.Verdict
		editIdx int
		ok      bool
	}{
		{"a", []security.ApprovalRequest{plain}, []security.Verdict{A}, -1, true},
		{"evet", []security.ApprovalRequest{plain}, []security.Verdict{A}, -1, true},
		{"D", []security.ApprovalRequest{plain, plain}, []security.Verdict{D, D}, -1, true},
		{"s", []security.ApprovalRequest{plain}, []security.Verdict{S}, -1, true},
		{"1,3", []security.ApprovalRequest{plain, plain, plain}, []security.Verdict{A, D, A}, -1, true},
		{"2", []security.ApprovalRequest{plain, plain, plain}, []security.Verdict{D, A, D}, -1, true},
		{"e", []security.ApprovalRequest{cmd}, []security.Verdict{A}, 0, true},
		{"e", []security.ApprovalRequest{plain}, nil, -1, false}, // düzenlenemez
		{"e2", []security.ApprovalRequest{plain, cmd}, []security.Verdict{A, A}, 1, true},
		{"e1", []security.ApprovalRequest{plain, cmd}, nil, -1, false},
		{"e", []security.ApprovalRequest{cmd, cmd}, nil, -1, false},
		{"1", []security.ApprovalRequest{plain}, nil, -1, false}, // tek istekte numara değil a/d/s
		{"4", []security.ApprovalRequest{plain, plain, plain}, nil, -1, false},
		{"x", []security.ApprovalRequest{plain, plain}, nil, -1, false},
		{"", []security.ApprovalRequest{plain}, nil, -1, false},
	}
	for _, c := range cases {
		got, edit, ok := tui.ParseAnswer(c.in, c.reqs)
		if ok != c.ok || edit != c.editIdx || strings.Join(vs(got), ",") != strings.Join(verdictStrings(c.want), ",") {
			t.Errorf("tui.ParseAnswer(%q, %d reqs) = %v,%d,%v want %v,%d,%v", c.in, len(c.reqs), vs(got), edit, ok, c.want, c.editIdx, c.ok)
		}
	}
}

func TestCLIApproverEdit(t *testing.T) {
	reqs := []security.ApprovalRequest{{Summary: "bash_exec: go test ./...", EditValue: "go test ./...", Risk: security.RiskMedium}}
	got, err := newCLIApprover(strings.NewReader("e\ngo test -run TestAdd ./calc\n"), io.Discard).Approve(context.Background(), reqs)
	if err != nil || got[0].Verdict != security.VerdictEdit || got[0].Edited != "go test -run TestAdd ./calc" {
		t.Fatalf("got %+v err %v", got, err)
	}
	got, _ = newCLIApprover(strings.NewReader("e\n\n"), io.Discard).Approve(context.Background(), reqs)
	if got[0].Verdict != security.VerdictDeny {
		t.Fatalf("empty edit should deny: %+v", got)
	}
}

func TestCLIApproverRetriesThenDenies(t *testing.T) {
	var out bytes.Buffer
	reqs := []security.ApprovalRequest{{Summary: "edit_file a.go (+1, -1)", Detail: "- x\n+ y\n", Risk: security.RiskMedium}}

	got, err := newCLIApprover(strings.NewReader("?\nhmm\na\n"), &out).Approve(context.Background(), reqs)
	if err != nil || got[0].Verdict != security.VerdictApprove {
		t.Fatalf("got %v err %v", got, err)
	}
	if !strings.Contains(out.String(), "edit_file a.go (+1, -1)") || !strings.Contains(out.String(), "+ y") {
		t.Fatalf("card missing details:\n%s", out.String())
	}

	got, _ = newCLIApprover(strings.NewReader("x\nq\nz\na\n"), io.Discard).Approve(context.Background(), reqs)
	if got[0].Verdict != security.VerdictDeny {
		t.Fatalf("after 3 invalid answers: %v", got)
	}
	got, _ = newCLIApprover(strings.NewReader(""), io.Discard).Approve(context.Background(), reqs)
	if got[0].Verdict != security.VerdictDeny {
		t.Fatalf("EOF: %v", got)
	}
}

func vs(r []security.Response) []string {
	out := make([]string, len(r))
	for i, x := range r {
		out[i] = string(x.Verdict)
	}
	return out
}

func verdictStrings(v []security.Verdict) []string {
	out := make([]string, len(v))
	for i, x := range v {
		out[i] = string(x)
	}
	return out
}

// Oturum izni verilemeyen çağrıda (metakarakterli komut, remember) kart "[s]"
// göstermiyordu ama "s" sessizce yalnızca onaya dönüşüyordu: kullanıcı izin
// verdiğini sanıyordu.
func TestPromptHidesSessionAllowForOnceOnly(t *testing.T) {
	once := []security.ApprovalRequest{{Summary: "remember: x", OnceOnly: true}}
	if p := tui.Prompt(once); strings.Contains(p, "[s]") || !strings.Contains(p, "verilemez") {
		t.Fatalf("single once-only prompt = %q", p)
	}
	if p := tui.Prompt([]security.ApprovalRequest{{Summary: "edit_file a"}}); !strings.Contains(p, "[s] oturum boyu izin") {
		t.Fatalf("normal prompt lost [s]: %q", p)
	}
	mixed := []security.ApprovalRequest{{Summary: "edit_file a"}, {Summary: "cat a | wc", OnceOnly: true}}
	if p := tui.Prompt(mixed); !strings.Contains(p, "s yalnızca onaylar") {
		t.Fatalf("mixed prompt does not explain: %q", p)
	}
	var out strings.Builder
	(&cliApprover{out: &out}).printCard(mixed)
	if !strings.Contains(out.String(), "cat a | wc   (risk: )") || !strings.Contains(out.String(), "(risk: ) *") {
		t.Fatalf("once-only item not marked on the card:\n%s", out.String())
	}
}

// Dosya içeriği terminal kaçışlarıyla onay kartını değiştiremez.
func TestApprovalCardShowsControlCharacters(t *testing.T) {
	var out bytes.Buffer
	(&cliApprover{out: &out}).printCard([]security.ApprovalRequest{{Summary: "edit\x1b[2K", Detail: "+rm x\r+ls\n+a\u202eb\tş"}})
	if got := out.String(); strings.ContainsAny(got, "\x1b\r\u202e") || !strings.Contains(got, `+rm x\r+ls`) || !strings.Contains(got, `+a\u202eb`+"\tş") {
		t.Fatalf("card:\n%q", got)
	}
}

// Regresyon: "agentd version" ve "agentd help" bir görev sanılıp gerçek bir
// oturum başlatıyordu.
func TestVersionAndHelpAreNotTasks(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"görev"}}]}`))
	}))
	defer srv.Close()
	t.Setenv("AGENTD_OLLAMA_URL", srv.URL)
	for arg, want := range map[string]string{"version": "agentd " + Version, "help": "Kullanım: agentd"} {
		e, out, errOut := env("", false)
		if code := run(context.Background(), []string{arg}, e); code != 0 || !strings.Contains(out.String()+errOut.String(), want) {
			t.Errorf("%s: exit %d\n%s%s", arg, code, out, errOut)
		}
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("model called %d times", n)
	}
	// Daha uzun bir istek bu sözcükle başlayabilir.
	e, out, errOut := env("", false)
	t.Chdir(t.TempDir())
	if code := run(context.Background(), []string{"version", "dosyasını", "güncelle"}, e); code != 0 || out.String() != "görev\n" {
		t.Errorf("bare task: exit %d\n%s%s", code, out, errOut)
	}
}
