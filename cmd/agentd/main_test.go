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

	"github.com/syhgorath/agatha/internal/security"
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
		{"llm down", []string{"--ollama-url", "http://127.0.0.1:1", "--workspace", ".", "--audit-log", "", "x"}, 1, "", "oturum başarısız"},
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

func TestParseVerdicts(t *testing.T) {
	A, D, S := security.VerdictApprove, security.VerdictDeny, security.VerdictSessionAllow
	cases := []struct {
		in   string
		n    int
		want []security.Verdict
		ok   bool
	}{
		{"a", 1, []security.Verdict{A}, true},
		{"D", 2, []security.Verdict{D, D}, true},
		{"s", 1, []security.Verdict{S}, true},
		{"1,3", 3, []security.Verdict{A, D, A}, true},
		{"2", 3, []security.Verdict{D, A, D}, true},
		{"1", 1, nil, false}, // tek istekte numara değil a/d/s beklenir
		{"4", 3, nil, false},
		{"x", 2, nil, false},
		{"", 1, nil, false},
	}
	for _, c := range cases {
		got, ok := parseVerdicts(c.in, c.n)
		if ok != c.ok || strings.Join(vs(got), ",") != strings.Join(vs(c.want), ",") {
			t.Errorf("parseVerdicts(%q,%d) = %v,%v want %v,%v", c.in, c.n, got, ok, c.want, c.ok)
		}
	}
}

func TestCLIApproverRetriesThenDenies(t *testing.T) {
	var out bytes.Buffer
	reqs := []security.ApprovalRequest{{Summary: "edit_file a.go (+1, -1)", Detail: "- x\n+ y\n", Risk: security.RiskMedium}}

	got, err := newCLIApprover(strings.NewReader("?\nhmm\na\n"), &out).Approve(context.Background(), reqs)
	if err != nil || got[0] != security.VerdictApprove {
		t.Fatalf("got %v err %v", got, err)
	}
	if !strings.Contains(out.String(), "edit_file a.go (+1, -1)") || !strings.Contains(out.String(), "+ y") {
		t.Fatalf("card missing details:\n%s", out.String())
	}

	got, _ = newCLIApprover(strings.NewReader("x\nq\nz\na\n"), io.Discard).Approve(context.Background(), reqs)
	if got[0] != security.VerdictDeny {
		t.Fatalf("after 3 invalid answers: %v", got)
	}
	got, _ = newCLIApprover(strings.NewReader(""), io.Discard).Approve(context.Background(), reqs)
	if got[0] != security.VerdictDeny {
		t.Fatalf("EOF: %v", got)
	}
}

func vs(v []security.Verdict) []string {
	out := make([]string, len(v))
	for i, x := range v {
		out[i] = string(x)
	}
	return out
}
