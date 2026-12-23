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

	"github.com/syhgorath/agatha/internal/daemon"
	"github.com/syhgorath/agatha/internal/llm"
)

func fastRetry(t *testing.T) {
	t.Helper()
	old := retryPolicy
	retryPolicy = llm.RetryPolicy{MaxAttempts: 3, Backoff: []time.Duration{time.Millisecond}}
	t.Cleanup(func() { retryPolicy = old })
}

// Faz 3d: geçici sağlayıcı hatası (503) oturumu düşürmez; yeniden denenir,
// kullanıcı uyarılır ve audit'e yazılır.
func TestTransientProviderErrorIsRetried(t *testing.T) {
	fastRetry(t)
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		if n.Add(1) <= 2 {
			http.Error(w, "loading model", http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"merhaba"}}]}`))
	}))
	defer srv.Close()
	auditPath := filepath.Join(t.TempDir(), "a.jsonl")
	e, out, errOut := env("", false)
	code := run(context.Background(), []string{"--ollama-url", srv.URL, "--workspace", t.TempDir(), "--audit-log", auditPath, "selam"}, e)
	if code != 0 || out.String() != "merhaba\n" {
		t.Fatalf("exit %d out %q\n%s", code, out, errOut)
	}
	if strings.Count(errOut.String(), "yeniden denenecek") != 2 || !strings.Contains(errOut.String(), "deneme=2/3") {
		t.Fatalf("user not warned about retries:\n%s", errOut)
	}
	data, _ := os.ReadFile(auditPath)
	if strings.Count(string(data), `"event":"llm_retry"`) != 2 {
		t.Fatalf("retries not audited:\n%s", data)
	}
}

// Bütçe aşılacaksa sağlayıcıya hiç gidilmez ve kullanıcıya nasıl sürdüreceği söylenir.
func TestTokenBudgetFlag(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"x"}}]}`))
	}))
	defer srv.Close()
	e, _, errOut := env("", false)
	code := run(context.Background(), []string{"--ollama-url", srv.URL, "--workspace", t.TempDir(), "--audit-log", "",
		"--db", filepath.Join(t.TempDir(), "a.db"), "--token-budget", "50", "selam"}, e)
	if code != 1 || !strings.Contains(errOut.String(), "token bütçesi aşıldı") || !strings.Contains(errOut.String(), "agentd --resume") {
		t.Fatalf("exit %d\n%s", code, errOut)
	}
	if got := n.Load(); got != 0 {
		t.Fatalf("provider called %d times despite the budget", got)
	}
}

// Daemon'daki oturumlar devre kesiciyi paylaşır: sunucu çökükse ilk oturum
// denemeleri tüketince ikinci oturum sunucuya gitmeden hemen hata alır.
func TestDaemonSharesCircuitBreaker(t *testing.T) {
	fastRetry(t)
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()

	dir, _ := os.MkdirTemp("/tmp", "agd")
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "s")
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan int, 1)
	var serveErr syncBuffer
	go func() {
		served <- run(ctx, []string{"serve", "--socket", socket, "--ollama-url", deadURL, "--audit-log", "", "--db", filepath.Join(t.TempDir(), "a.db")},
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
	submit := func() string {
		c, err := daemon.Dial(socket)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		c.Send(daemon.Message{Type: daemon.TypeStart, Prompt: "x", Workspace: t.TempDir(), ReadOnly: true})
		for {
			m, err := c.Recv()
			if err != nil {
				t.Fatalf("recv: %v", err)
			}
			if m.Type == daemon.TypeError || m.Type == daemon.TypeResult {
				return m.Error
			}
		}
	}
	if first := submit(); !strings.Contains(first, "gave up after 3 attempts") {
		t.Fatalf("first session: %q", first)
	}
	if second := submit(); !strings.Contains(second, "circuit breaker open") {
		t.Fatalf("second session did not fail fast: %q", second)
	}
}
