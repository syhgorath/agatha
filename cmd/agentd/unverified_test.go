package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Testler düşerken "geçti" diyen model: cevap gösterilir ama hem tek seferlik
// kipte hem daemon üzerinden DOĞRULANMADI uyarısı eklenir. Boş dizinde
// "make check" her zaman başarısızdır ve hiçbir şey yapmaz.
func TestUnverifiedAnswerIsFlagged(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r) // bağlam penceresi sorgusu
			return
		}
		if n.Add(1)%3 == 1 {
			w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"bash_exec","arguments":"{\"command\":\"make check\"}"}}]}}]}`))
			return
		}
		w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"testler geçti"}}]}`))
	}))
	defer srv.Close()

	dir, _ := os.MkdirTemp("/tmp", "agd")
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "s")
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan int, 1)
	go func() {
		served <- run(ctx, []string{"serve", "--socket", socket, "--ollama-url", srv.URL, "--audit-log", "", "--db", filepath.Join(dir, "a.db")},
			runEnv{stdin: strings.NewReader(""), stdout: io.Discard, stderr: io.Discard})
	}()
	defer func() { cancel(); <-served }()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(socket); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("daemon did not start")
		}
	}

	audit := filepath.Join(dir, "audit.jsonl")
	for name, args := range map[string][]string{
		"one-shot": {"--ollama-url", srv.URL, "--audit-log", audit, "--workspace", t.TempDir(), "x"},
		"daemon":   {"--daemon", "--socket", socket, "--workspace", t.TempDir(), "x"},
	} {
		e, out, errOut := env("a\n", true)
		if code := run(context.Background(), args, e); code != 0 || out.String() != "testler geçti\n" {
			t.Fatalf("%s: code=%d out=%q stderr:\n%s", name, code, out, errOut)
		}
		if !strings.Contains(errOut.String(), "DOĞRULANMADI: bu oturumda `make check`") {
			t.Errorf("%s: no warning, stderr:\n%s", name, errOut)
		}
	}
	if b, _ := os.ReadFile(audit); !strings.Contains(string(b), `"outcome":"unverified"`) {
		t.Errorf("session_end not marked unverified:\n%s", b)
	}
}
