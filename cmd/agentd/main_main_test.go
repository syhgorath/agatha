package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/syhgorath/agatha/internal/mcp/mcptest"
)

// TestMain, testlerin varsayılan yolları (~/.agentd/audit.jsonl,
// ~/.agentd/agatha.db) kullanıp gerçek ev dizinine yazmasını önler.
func TestMain(m *testing.M) {
	mcptest.MaybeRun() // MCP testlerinde bu ikili sahte MCP sunucusu olarak da başlatılır
	if os.Getenv("AGENTD_TEST_MAIN") != "" {
		main() // ayrı süreç gerektiren testler gerçek agentd'yi böyle başlatır
	}
	home, err := os.MkdirTemp("", "agentd-test-home-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Setenv("HOME", home)
	os.Unsetenv("AGENTD_DB_PATH")
	code := m.Run()
	os.RemoveAll(home)
	os.Exit(code)
}

// Regresyon: CLI testleri --db / --audit-log vermeden çalışınca varsayılan
// yollar (~/.agentd/...) gerçek ev dizinine yazılıyordu. Varsayılanlar HOME'u
// izlemeli ve test koşusu geçici bir HOME kullanmalı.
func TestDefaultPathsStayInTestHome(t *testing.T) {
	home := os.Getenv("HOME")
	if !strings.Contains(filepath.Base(home), "agentd-test-home-") {
		t.Fatalf("tests run with the real HOME (%s); TestMain must isolate it", home)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
	}))
	defer srv.Close()

	e, _, errOut := env("", false)
	if code := run(context.Background(), []string{"--ollama-url", srv.URL, "--workspace", t.TempDir(), "x"}, e); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	for _, name := range []string{"agatha.db", "audit.jsonl"} {
		if _, err := os.Stat(filepath.Join(home, ".agentd", name)); err != nil {
			t.Errorf("default %s not under the test HOME: %v", name, err)
		}
	}
}
