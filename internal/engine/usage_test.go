package engine

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/syhgorath/agatha/internal/events"
	"github.com/syhgorath/agatha/internal/events/types"
	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/store"
)

// watchUsage, yayınlanan TokensUsed olaylarını toplar.
func watchUsage(e *Engine) *[]types.Envelope {
	var got []types.Envelope
	e.bus = events.NewBus()
	e.bus.Subscribe(types.KindTokensUsed, func(_ context.Context, ev types.Envelope) error {
		got = append(got, ev)
		return nil
	})
	return &got
}

// Model ve bütçe ilk cevaptan önce bilinir; sonra her çağrı toplamı büyütür.
func TestTokensUsedFollowsTheBudget(t *testing.T) {
	p := &usageProvider{scriptedProvider: scriptedProvider{replies: append(loopReplies(1), final("bitti"))}, prompt: 20000}
	e := New(p, &fakeTools{outputs: map[string]string{"read_file": "x"}}, nil, Config{Model: "yerel", TokenBudget: 90000})
	got := watchUsage(e)
	if _, err := e.Run(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	want := []types.TokensUsed{{Model: "yerel", Budget: 90000}, {Model: "yerel", Spent: 20010, Budget: 90000}, {Model: "yerel", Spent: 40020, Budget: 90000}}
	if len(*got) != len(want) {
		t.Fatalf("events = %+v", *got)
	}
	for i, ev := range *got {
		if ev.Payload != want[i] {
			t.Errorf("event %d = %+v, want %+v", i, ev.Payload, want[i])
		}
	}
}

type namedProvider struct {
	llm.Provider
	model string
}

func (n namedProvider) Complete(ctx context.Context, m []llm.Message, d []llm.ToolDef) (*llm.Completion, error) {
	c, err := n.Provider.Complete(ctx, m, d)
	if c != nil {
		c.Model = n.model
	}
	return c, err
}

// Yönlendirici güçlü modeli seçtiyse cevabı veren model görünür.
func TestTokensUsedNamesTheAnsweringModel(t *testing.T) {
	e := New(namedProvider{&scriptedProvider{replies: []llm.Message{final("bitti")}}, "güçlü"}, &fakeTools{}, nil, Config{Model: "yerel"})
	got := watchUsage(e)
	if _, err := e.Run(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	if last := (*got)[len(*got)-1].Payload.(types.TokensUsed); last.Model != "güçlü" || last.Spent == 0 || last.Budget != 0 {
		t.Errorf("last = %+v", last)
	}
}

// Alt ajan kendi harcamasını kendi kimliğiyle bildirir; bitince ana oturumun
// toplamına geçtiği söylenir, böylece iki kez sayılmaz.
func TestTokensUsedAbsorbsSubAgents(t *testing.T) {
	p := &usageProvider{scriptedProvider: scriptedProvider{replies: []llm.Message{
		toolCall("s", SpawnToolName, spawnTask),
		toolCall("r", "read_file", `{"path":"a.go"}`), // alt ajan
		final("- a.go:1 X var"),                       // alt ajan
		final("bitti"),
	}}, prompt: 3000}
	e := newSpawnEngine(p, childTools(), Config{SessionID: "ana", TokenBudget: 100000})
	got := watchUsage(e)
	if _, err := e.Run(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	child, childSpent, before, absorbed := "", 0, 0, false
	for _, ev := range *got {
		u := ev.Payload.(types.TokensUsed)
		switch {
		case ev.SessionID != "ana":
			if child, childSpent = ev.SessionID, u.Spent; ev.TraceID != "ana" {
				t.Errorf("sub-agent event without its parent: %+v", ev)
			}
		case u.Absorbed != "":
			if absorbed = true; u.Absorbed != child || childSpent == 0 || u.Spent != before+childSpent {
				t.Errorf("absorbed %+v after child %q spent %d and parent %d", u, child, childSpent, before)
			}
		default:
			before = u.Spent
		}
	}
	if !absorbed || before != e.spent {
		t.Errorf("absorbed = %v, last total = %d, spent = %d", absorbed, before, e.spent)
	}
}

// Kayıtlı toplam, sıkıştırma için istenen özetin harcamasını da içerir.
func TestSummaryUsageIsStored(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	p := &usageProvider{scriptedProvider: scriptedProvider{replies: []llm.Message{final("özet")}}, prompt: 500}
	e := New(p, &fakeTools{}, nil, Config{SessionID: "s", Model: "m", Workspace: "/w", Store: st})
	if err := e.createSession(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := e.summarize(ctx, []llm.Message{{Role: llm.RoleUser, Content: "kısa"}}); err != nil {
		t.Fatal(err)
	}
	if u, err := st.Usage(ctx, "s"); err != nil || len(u) != 1 || u[0] != (store.ModelUsage{Model: "m", Tokens: 510}) {
		t.Errorf("usage = %+v, %v", u, err)
	}
}
