package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// --reasoning-effort modele giden isteğe yazılır; verilmezse alan hiç
// gönderilmez (düşünme desteklemeyen sağlayıcılar bilinmeyen alanı reddedebilir).
func TestReasoningEffortFlag(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		env     string
		want    string
		notWant string
	}{
		{name: "off", args: []string{"--reasoning-effort", "none"}, want: `"reasoning_effort":"none"`},
		{name: "env", env: "low", want: `"reasoning_effort":"low"`},
		{name: "unset", notWant: "reasoning_effort"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("AGENTD_REASONING_EFFORT", tc.env)
			var mu sync.Mutex
			var bodies []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost {
					http.NotFound(w, r)
					return
				}
				b, _ := io.ReadAll(r.Body)
				mu.Lock()
				bodies = append(bodies, string(b))
				mu.Unlock()
				w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"tamam"}}]}`))
			}))
			defer srv.Close()
			e, _, errOut := env("", false)
			args := append([]string{"--ollama-url", srv.URL, "--workspace", t.TempDir(), "--api-key-env", "",
				"--audit-log", filepath.Join(t.TempDir(), "a.jsonl")}, tc.args...)
			if code := run(context.Background(), append(args, "selam"), e); code != 0 {
				t.Fatalf("exit %d: %s", code, errOut.String())
			}
			if len(bodies) != 1 {
				t.Fatalf("model called %d times", len(bodies))
			}
			if tc.want != "" && !strings.Contains(bodies[0], tc.want) {
				t.Fatalf("request lacks %s:\n%s", tc.want, bodies[0])
			}
			if tc.notWant != "" && strings.Contains(bodies[0], tc.notWant) {
				t.Fatalf("request must not contain %s:\n%s", tc.notWant, bodies[0])
			}
		})
	}
}

// Geçersiz değer modele gitmeden, hem tek seferlik çalıştırmada hem serve'de reddedilir.
func TestReasoningEffortInvalid(t *testing.T) {
	var called atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called.Store(true) }))
	defer srv.Close()

	e, _, errOut := env("", false)
	code := run(context.Background(), []string{"--ollama-url", srv.URL, "--workspace", t.TempDir(), "--audit-log", "",
		"--reasoning-effort", "off", "selam"}, e)
	if code != 2 || !strings.Contains(errOut.String(), `geçersiz reasoning-effort "off"`) {
		t.Fatalf("run: exit %d, stderr %q", code, errOut.String())
	}
	e, _, errOut = env("", false)
	code = run(context.Background(), []string{"serve", "--socket", filepath.Join(t.TempDir(), "s.sock"),
		"--ollama-url", srv.URL, "--reasoning-effort", "max"}, e)
	if code != 2 || !strings.Contains(errOut.String(), `geçersiz reasoning-effort "max"`) {
		t.Fatalf("serve: exit %d, stderr %q", code, errOut.String())
	}
	if called.Load() {
		t.Fatal("model was called with an invalid setting")
	}
}

// serve'e verilen ayar, daemon'da başlayan oturumların isteklerine de yazılır.
func TestReasoningEffortServe(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		mu.Unlock()
		w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"tamam"}}]}`))
	}))
	defer srv.Close()

	dir, _ := os.MkdirTemp("/tmp", "agd") // Unix soket yolu kısa olmalı
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "s")
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan int, 1)
	var serveErr syncBuffer
	go func() {
		served <- run(ctx, []string{"serve", "--socket", socket, "--ollama-url", srv.URL, "--audit-log", "",
			"--db", filepath.Join(t.TempDir(), "a.db"), "--reasoning-effort", "none"},
			runEnv{stdin: strings.NewReader(""), stdout: io.Discard, stderr: &serveErr})
	}()
	defer func() { cancel(); <-served }()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(socket); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("daemon did not start:\n%s", serveErr.String())
		}
	}

	e, out, errOut := env("", false)
	if code := run(context.Background(), []string{"--daemon", "--socket", socket, "--workspace", t.TempDir(), "--read-only", "selam"}, e); code != 0 || out.String() != "tamam\n" {
		t.Fatalf("submit: code=%d out=%q stderr:\n%s", code, out, errOut)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 1 || !strings.Contains(bodies[0], `"reasoning_effort":"none"`) {
		t.Fatalf("daemon session request lacks reasoning_effort: %q", bodies)
	}
}
