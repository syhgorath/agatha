package engine

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/syhgorath/agatha/internal/audit"
	"github.com/syhgorath/agatha/internal/llm"
)

// usageProvider, her yanıtta verilen prompt token sayısını bildirir.
type usageProvider struct {
	scriptedProvider
	prompt int
}

func (p *usageProvider) Complete(ctx context.Context, msgs []llm.Message, defs []llm.ToolDef) (*llm.Completion, error) {
	c, err := p.scriptedProvider.Complete(ctx, msgs, defs)
	if c != nil {
		c.Usage.PromptTokens = p.prompt
		c.Usage.CompletionTokens = 10
	}
	return c, err
}

func loopReplies(n int) []llm.Message {
	var r []llm.Message
	for i := 0; i < n; i++ {
		r = append(r, toolCall("c", "read_file", `{}`))
	}
	return r
}

// Bütçe, aşacak çağrı yapılmadan önce durdurur; oturum açık bir hatayla biter.
func TestTokenBudgetStopsBeforeExceeding(t *testing.T) {
	p := &usageProvider{scriptedProvider: scriptedProvider{replies: loopReplies(20)}, prompt: 1000}
	e := New(p, &fakeTools{outputs: map[string]string{"read_file": "x"}}, nil, Config{TokenBudget: 2500, MaxSteps: 20})
	res, err := e.Run(context.Background(), "x")
	if !errors.Is(err, ErrTokenBudget) || !strings.Contains(err.Error(), "budget is 2500") {
		t.Fatalf("err = %v", err)
	}
	// Her çağrı ~1010 token: iki çağrı (2020) sığar, üçüncüsü bütçeyi aşacağı için yapılmaz.
	if len(p.calls) != 2 || res.Steps != 3 {
		t.Fatalf("calls=%d steps=%d", len(p.calls), res.Steps)
	}
}

// Güvenli taraf: sağlayıcı az bildirse de yerel tahmin büyükse o sayılır (ve tersi).
func TestTokenBudgetCountsTheLarger(t *testing.T) {
	big := strings.Repeat("x", 40000) // ~12000 token tahmini
	p := &usageProvider{scriptedProvider: scriptedProvider{replies: loopReplies(5)}, prompt: 3}
	e := New(p, &fakeTools{outputs: map[string]string{"read_file": "x"}}, nil, Config{TokenBudget: 20000, MaxSteps: 5})
	if _, err := e.Run(context.Background(), big); !errors.Is(err, ErrTokenBudget) || len(p.calls) != 1 {
		t.Fatalf("estimate ignored: err=%v calls=%d", err, len(p.calls))
	}
	p = &usageProvider{scriptedProvider: scriptedProvider{replies: loopReplies(5)}, prompt: 15000}
	e = New(p, &fakeTools{outputs: map[string]string{"read_file": "x"}}, nil, Config{TokenBudget: 20000, MaxSteps: 5})
	if _, err := e.Run(context.Background(), "x"); !errors.Is(err, ErrTokenBudget) || len(p.calls) != 1 {
		t.Fatalf("provider count ignored: err=%v calls=%d", err, len(p.calls))
	}
}

func TestTokenBudgetZeroIsUnlimited(t *testing.T) {
	p := &usageProvider{scriptedProvider: scriptedProvider{replies: append(loopReplies(5), llm.Message{Role: llm.RoleAssistant, Content: "bitti"})}, prompt: 1 << 30}
	e := New(p, &fakeTools{outputs: map[string]string{"read_file": "x"}}, nil, Config{MaxSteps: 10})
	if res, err := e.Run(context.Background(), "x"); err != nil || res.Answer != "bitti" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

// Sağlayıcı ile tahmin %5'ten fazla ayrışırsa oturumda bir kez bildirilir.
func TestTokenDriftAuditedOnce(t *testing.T) {
	var log bytes.Buffer
	p := &usageProvider{scriptedProvider: scriptedProvider{replies: append(loopReplies(3), llm.Message{Role: llm.RoleAssistant, Content: "ok"})}, prompt: 5}
	e := New(p, &fakeTools{outputs: map[string]string{"read_file": "x"}}, nil, Config{Audit: audit.New(&log)})
	if _, err := e.Run(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(log.String(), `"event":"token_usage_drift"`); n != 1 {
		t.Fatalf("drift records = %d, want 1:\n%s", n, log.String())
	}
	if !strings.Contains(log.String(), "provider=5 estimate=") {
		t.Fatalf("drift detail missing:\n%s", log.String())
	}
}

// Sağlayıcı ile tahmin yakınsa uyarı yazılmaz.
func TestNoDriftWhenClose(t *testing.T) {
	var log bytes.Buffer
	msgs := []llm.Message{{Role: llm.RoleSystem, Content: DefaultSystemPrompt}, {Role: llm.RoleUser, Content: "x"}}
	p := &usageProvider{scriptedProvider: scriptedProvider{replies: []llm.Message{{Role: llm.RoleAssistant, Content: "ok"}}},
		prompt: freshEstimate(msgs, (&fakeTools{}).Definitions())}
	e := New(p, &fakeTools{}, nil, Config{Audit: audit.New(&log)})
	if _, err := e.Run(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(log.String(), "token_usage_drift") {
		t.Fatalf("drift reported for an exact match:\n%s", log.String())
	}
}

// Sıkıştırma özeti de bütçeden harcar: bütçe yetmiyorsa özet istenmez,
// sıkıştırma özetsiz yönteme (en eski adımları atma) düşer.
func TestSummaryRespectsTokenBudget(t *testing.T) {
	p := &usageProvider{scriptedProvider: scriptedProvider{replies: []llm.Message{{Role: llm.RoleAssistant, Content: "özet"}}}, prompt: 10}
	e := New(p, &fakeTools{}, nil, Config{TokenBudget: 1000})
	e.spent = 995
	_, err := e.summarize(context.Background(), []llm.Message{{Role: llm.RoleUser, Content: strings.Repeat("a", 400)}})
	if !errors.Is(err, ErrTokenBudget) || len(p.calls) != 0 {
		t.Fatalf("err=%v calls=%d", err, len(p.calls))
	}
	e.spent = 0
	if s, err := e.summarize(context.Background(), []llm.Message{{Role: llm.RoleUser, Content: "kısa"}}); err != nil || s != "özet" || e.spent == 0 {
		t.Fatalf("summary within budget: %q %v spent=%d", s, err, e.spent)
	}
}
