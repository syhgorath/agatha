package engine

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/syhgorath/agatha/internal/audit"
	"github.com/syhgorath/agatha/internal/llm"
)

// probingProvider, sunucunun bağlam penceresini bildirebilen sahte sağlayıcıdır.
type probingProvider struct {
	scriptedProvider
	window int
	ok     bool
	probes int
}

func (p *probingProvider) ServerContextWindow(context.Context) (int, bool) {
	p.probes++
	return p.window, p.ok
}

func toolThenAnswer() []llm.Message {
	return []llm.Message{
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "c1", Type: "function", Function: llm.FunctionCall{Name: "read_file", Arguments: "a"}}}},
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "c2", Type: "function", Function: llm.FunctionCall{Name: "read_file", Arguments: "b"}}}},
		{Role: llm.RoleAssistant, Content: "bitti"},
	}
}

// Ollama modeli 4096 bağlamla çalıştırırken ajan 8192 varsayıyordu: sıkıştırma
// ~6100 token'a kadar başlamaz, sunucu ise eski mesajları sessizce atardı.
func TestContextProbeLowersCompactionWindow(t *testing.T) {
	p := &probingProvider{scriptedProvider: scriptedProvider{replies: toolThenAnswer()}, window: 4096, ok: true}
	var log, userLog bytes.Buffer
	e := New(p, &fakeTools{outputs: map[string]string{"read_file": "x"}}, nil,
		Config{ContextTokens: 8192, Audit: audit.New(&log), Logger: slog.New(slog.NewTextHandler(&userLog, nil))})
	if _, err := e.Run(context.Background(), "oku"); err != nil {
		t.Fatal(err)
	}
	if e.compactor.ContextTokens != 4096 {
		t.Fatalf("compaction window = %d, want the server's 4096", e.compactor.ContextTokens)
	}
	if e.compactor.Threshold() != 3072 {
		t.Fatalf("threshold = %d, want 3072", e.compactor.Threshold())
	}
	if p.probes != 1 {
		t.Fatalf("server probed %d times, want once per session", p.probes)
	}
	if !strings.Contains(log.String(), `"event":"context_window"`) || !strings.Contains(log.String(), "server=4096 configured=8192") {
		t.Fatalf("reduction not audited:\n%s", log.String())
	}
	// Uyarı, oturumun logger'ına gider (varsayılan slog'a değil: gerçek
	// denemede farklı biçimde ve --log-level'dan bağımsız basılıyordu).
	if !strings.Contains(userLog.String(), "level=WARN") || !strings.Contains(userLog.String(), "server_tokens=4096") {
		t.Fatalf("user not warned through the session logger:\n%s", userLog.String())
	}
}

func TestContextProbeKeepsSmallerConfiguredWindow(t *testing.T) {
	for _, tc := range []struct {
		name   string
		window int
		ok     bool
	}{
		{"server larger", 40960, true},
		{"server unknown", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &probingProvider{scriptedProvider: scriptedProvider{replies: toolThenAnswer()}, window: tc.window, ok: tc.ok}
			e := New(p, &fakeTools{outputs: map[string]string{"read_file": "x"}}, nil, Config{ContextTokens: 8192})
			if _, err := e.Run(context.Background(), "oku"); err != nil {
				t.Fatal(err)
			}
			if e.compactor.ContextTokens != 8192 {
				t.Fatalf("window = %d, want configured 8192 kept", e.compactor.ContextTokens)
			}
		})
	}
}

// Sıkıştırma kapalıysa (ContextTokens 0) sunucu hiç sorgulanmaz.
func TestContextProbeSkippedWithoutCompaction(t *testing.T) {
	p := &probingProvider{scriptedProvider: scriptedProvider{replies: toolThenAnswer()}, window: 4096, ok: true}
	e := New(p, &fakeTools{outputs: map[string]string{"read_file": "x"}}, nil, Config{})
	if _, err := e.Run(context.Background(), "oku"); err != nil {
		t.Fatal(err)
	}
	if p.probes != 0 {
		t.Fatalf("probed %d times with compaction off", p.probes)
	}
}
