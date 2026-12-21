package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRunEndToEnd(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"merhaba"}}]}`))
	}))
	defer srv.Close()

	var out, errOut bytes.Buffer
	code := run(context.Background(), []string{"--ollama-url", srv.URL, "--workspace", t.TempDir(), "--api-key-env", "", "selam"}, &out, &errOut)
	if code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, errOut.String())
	}
	if out.String() != "merhaba\n" {
		t.Fatalf("stdout = %q", out.String())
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
		{"llm down", []string{"--ollama-url", "http://127.0.0.1:1", "--workspace", ".", "x"}, 1, "", "oturum başarısız"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			code := run(context.Background(), c.args, &out, &errOut)
			if code != c.code || out.String() != c.stdout || !strings.Contains(errOut.String(), c.stderr) {
				t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
			}
		})
	}
}
