package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/security"
)

// taskProvider, yanıtını görev metnine göre veren eşzamanlı güvenli bir
// modeldir: her görevin (ana istek dahil) kendi yanıt sırası vardır.
type taskProvider struct {
	mu      sync.Mutex
	replies map[string][]llm.Message
	calls   map[string][][]llm.Message
	before  func(ctx context.Context, task string, n int) // kilitsiz çağrılır
	tokens  int
}

func (p *taskProvider) Complete(ctx context.Context, m []llm.Message, _ []llm.ToolDef) (*llm.Completion, error) {
	task := m[1].Content
	p.mu.Lock()
	if p.calls == nil {
		p.calls = map[string][][]llm.Message{}
	}
	n := len(p.calls[task])
	p.calls[task] = append(p.calls[task], slices.Clone(m))
	p.mu.Unlock()
	if p.before != nil {
		p.before(ctx, task, n)
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if n >= len(p.replies[task]) {
		return nil, fmt.Errorf("script exhausted for %q", task)
	}
	t := max(p.tokens, 5)
	return &llm.Completion{Message: p.replies[task][n], Usage: llm.Usage{PromptTokens: t - 1, CompletionTokens: 1, TotalTokens: t}}, nil
}

// spawns, her görev için aynı adımda bir spawn_subagent çağrısı üretir.
func spawns(profile string, tasks ...string) llm.Message {
	m := llm.Message{Role: llm.RoleAssistant}
	for _, task := range tasks {
		args, _ := json.Marshal(map[string]string{"task": task, "profile": profile})
		m.ToolCalls = append(m.ToolCalls, toolCall("call-"+task, SpawnToolName, string(args)).ToolCalls...)
	}
	return m
}

// barrier, n çağrı aynı anda beklemeden geçirmez; süre dolarsa test düşer.
func barrier(t *testing.T, n int) func() {
	var mu sync.Mutex
	arrived, all := 0, make(chan struct{})
	return func() {
		mu.Lock()
		if arrived++; arrived == n {
			close(all)
		}
		mu.Unlock()
		select {
		case <-all:
		case <-time.After(10 * time.Second):
			t.Error("the sub-agents did not run at the same time")
		}
	}
}

func TestSiblingSubAgentsRunAtTheSameTime(t *testing.T) {
	meet := barrier(t, 3)
	read := toolCall("r", "read_file", `{"path":"a"}`)
	p := &taskProvider{replies: map[string][]llm.Message{
		"ana": {spawns("", "A", "B", "C"), final("bitti")},
		"A":   {read, final("- a")}, "B": {read, final("- b")}, "C": {read, final("- c")},
	}}
	p.before = func(_ context.Context, task string, n int) {
		if task != "ana" && n == 0 {
			meet()
		}
		if task == "A" && n == 1 {
			time.Sleep(50 * time.Millisecond) // ilk çağrı en son biter
		}
	}
	e := newSpawnEngine(p, nil, Config{})
	e.tools.(*spawnSession).spawn.tools = lockedTools{childTools(), new(sync.Mutex)}
	res, err := e.Run(context.Background(), "ana")
	if err != nil {
		t.Fatal(err)
	}
	// Raporlar bitiş sırasıyla değil çağrı sırasıyla döner.
	msgs := p.calls["ana"][1]
	for i, want := range []string{"a", "b", "c"} {
		m := msgs[len(msgs)-3+i]
		if m.ToolCallID != "call-"+strings.ToUpper(want) || !slices.Equal(parseReport(t, m.Content).Summary, []string{want}) {
			t.Errorf("report %d = %+v", i, m)
		}
	}
	if res.Usage.TotalTokens != 8*5 {
		t.Errorf("usage = %+v, want every sub-agent counted", res.Usage)
	}
}

type lockedTools struct {
	*fakeTools
	mu *sync.Mutex
}

func (l lockedTools) Execute(ctx context.Context, name, args string) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.fakeTools.Execute(ctx, name, args)
}

// En fazla üçü aynı anda çalışır; kalanlar yer açılınca başlar.
func TestParallelSubAgentsAreLimited(t *testing.T) {
	var mu sync.Mutex
	running, most := 0, 0
	p := &taskProvider{replies: map[string][]llm.Message{"ana": {spawns("", "A", "B", "C", "D", "E"), final("bitti")}}}
	for _, task := range []string{"A", "B", "C", "D", "E"} {
		p.replies[task] = []llm.Message{toolCall("r", "read_file", `{"path":"a"}`), final("- x")}
	}
	p.before = func(_ context.Context, task string, n int) {
		if task == "ana" {
			return
		}
		mu.Lock()
		if n == 0 {
			running++
			most = max(most, running)
		} else {
			running--
		}
		mu.Unlock()
		time.Sleep(20 * time.Millisecond)
	}
	e := newSpawnEngine(p, nil, Config{})
	e.tools.(*spawnSession).spawn.tools = lockedTools{childTools(), new(sync.Mutex)}
	if _, err := e.Run(context.Background(), "ana"); err != nil {
		t.Fatal(err)
	}
	if most != maxParallelSubAgents || len(p.calls["E"]) != 2 {
		t.Fatalf("most = %d, E calls = %d", most, len(p.calls["E"]))
	}
}

// Aynı anda ayrılan bütçelerin toplamı kalanı aşamaz; bitenin payı geri döner.
func TestParallelBudgetsNeverExceedTheRemainder(t *testing.T) {
	e := New(nil, nil, nil, Config{TokenBudget: 60000})
	var got []int
	for range 4 {
		b, err := e.subAgentBudget()
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, b)
	}
	if !slices.Equal(got, []int{18000, 18000, 18000, 6000}) {
		t.Fatalf("budgets = %v", got)
	}
	if _, err := e.subAgentBudget(); err == nil {
		t.Fatal("over-committed")
	}
	e.releaseBudget(18000)
	if b, err := e.subAgentBudget(); err != nil || b != 18000 {
		t.Fatalf("released budget not reused: %d %v", b, err)
	}
	// Bitmiş alt ajanlar ayrılmış bütçe bırakmaz.
	p := &taskProvider{replies: map[string][]llm.Message{"ana": {spawns("", "A", "B"), final("bitti")}}}
	e = newSpawnEngine(p, childTools(), Config{TokenBudget: 60000})
	if _, err := e.Run(context.Background(), "ana"); err != nil || e.reserved != 0 {
		t.Fatalf("err=%v reserved=%d", err, e.reserved)
	}
}

func newParallelWriters(t *testing.T, ap security.Approver, replies map[string][]llm.Message) (*writeSession, *taskProvider) {
	t.Helper()
	s := newWriteSession(t, ap, Config{})
	os.WriteFile(filepath.Join(s.dir, "b.txt"), []byte("eski\n"), 0o644)
	p := &taskProvider{replies: replies}
	s.provider = p
	return s, p
}

const (
	editB = `{"path":"b.txt","old_text":"eski","new_text":"yeni"}`
	touch = `{"command":"touch x.txt"}`
)

// İki yazan alt ajan ayrı kopyalarda çalışır, kartları tek tek sorulur ve
// hangi görev için olduklarını söyler; sonuçlar çakışmadan uygulanır.
func TestParallelWriters(t *testing.T) {
	var mu sync.Mutex
	open, asked := 0, []string{}
	ap := ctxApprover(func(_ context.Context, r []security.ApprovalRequest) ([]security.Response, error) {
		mu.Lock()
		open++
		if open > 1 {
			t.Error("two approval cards at the same time")
		}
		asked = append(asked, r[0].Detail)
		mu.Unlock()
		time.Sleep(50 * time.Millisecond)
		mu.Lock()
		open--
		mu.Unlock()
		return security.All(len(r), security.VerdictApprove), nil
	})
	s, p := newParallelWriters(t, ap, map[string][]llm.Message{
		"ana": {spawns(profileWrite, "A", "B"), final("x"), final("bitti")},
		"A":   {toolCall("e", "edit_file", editA), toolCall("t", "bash_exec", touch), final("- a"), final("- a")},
		"B":   {toolCall("e", "edit_file", editB), toolCall("t", "bash_exec", touch), final("- b"), final("- b")},
	})
	meet := barrier(t, 2)
	p.before = func(_ context.Context, task string, n int) {
		if task != "ana" && n == 1 {
			meet() // ikisi de düzenledi, ikisi de komut isteyecek
		}
	}
	if _, err := s.Run(context.Background(), "ana"); err != nil {
		t.Fatal(err)
	}
	slices.Sort(asked)
	if len(asked) != 2 || !strings.HasPrefix(asked[0], "Görev: A\n") || !strings.Contains(asked[0], "a.txt") || strings.Contains(asked[0], "b.txt") ||
		!strings.HasPrefix(asked[1], "Görev: B\n") {
		t.Fatalf("cards = %q", asked)
	}
	if s.a(t) != "eski\n" || len(s.unapplied) != 2 {
		t.Fatalf("a=%q unapplied=%v", s.a(t), s.unapplied)
	}
	// x.txt'yi ikisi de aynı içerikle oluşturdu: ikinci uygulama yalnızca
	// kendi farkını yazar.
	for id := range s.unapplied {
		if _, err := s.tools.Execute(context.Background(), ApplyToolName, `{"change_id":"`+id+`"}`); err != nil {
			t.Fatal(err)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(s.dir, "b.txt")); s.a(t) != "yeni\n" || string(b) != "yeni\n" {
		t.Fatalf("a=%q b=%q", s.a(t), b)
	}
	s.noWorktree(t)
}

// Bir alt ajan onay beklerken süre dolarsa süren kardeşi durdurulur ve oturum
// duraklar; bitmiş kardeşinin raporu kaybolmaz.
func TestApprovalTimeoutStopsSiblings(t *testing.T) {
	doneA, startedC := make(chan struct{}), make(chan struct{})
	ap := ctxApprover(func(context.Context, []security.ApprovalRequest) ([]security.Response, error) {
		<-doneA
		<-startedC
		time.Sleep(100 * time.Millisecond)
		return nil, security.ErrApprovalTimeout
	})
	s, p := newParallelWriters(t, ap, map[string][]llm.Message{
		"ana": {spawns(profileWrite, "A", "B", "C"), final("olmamalı")},
		"A":   {toolCall("e", "edit_file", editA), final("- a"), final("- a")},
		"B":   {toolCall("t", "bash_exec", touch)},
		"C":   {final("- c")},
	})
	p.before = func(ctx context.Context, task string, n int) {
		switch {
		case task == "A" && n == 2:
			close(doneA)
		case task == "C":
			close(startedC)
			select {
			case <-ctx.Done():
			case <-time.After(10 * time.Second):
				t.Error("the sibling was not stopped")
			}
		}
	}
	if _, err := s.Run(context.Background(), "ana"); !errors.Is(err, security.ErrApprovalTimeout) {
		t.Fatalf("err = %v", err)
	}
	var answered []string
	for _, m := range s.Messages() {
		if m.Role == llm.RoleTool {
			answered = append(answered, m.ToolCallID)
		}
	}
	if !slices.Equal(answered, []string{"call-A"}) || len(s.unapplied) != 1 || len(p.calls["ana"]) != 1 {
		t.Fatalf("answered=%v unapplied=%v", answered, s.unapplied)
	}
	s.noWorktree(t)
}

// Araya giren bir değişiklik grubu böler: sonraki alt ajan onu görmelidir.
func TestSubAgentAfterAnEditSeesIt(t *testing.T) {
	step := spawns("", "A")
	step.ToolCalls = append(step.ToolCalls, toolCall("e", "edit_file", editA).ToolCalls...)
	step.ToolCalls = append(step.ToolCalls, spawns("", "B").ToolCalls...)
	read := toolCall("r", "read_file", `{"path":"a.txt"}`)
	s, p := newParallelWriters(t, approveAll{}, map[string][]llm.Message{
		"ana": {step, final("bitti"), final("bitti")}, "A": {read, final("- a")}, "B": {read, final("- b")},
	})
	if _, err := s.Run(context.Background(), "ana"); err != nil {
		t.Fatal(err)
	}
	if a, b := lastTool(p.calls["A"][1]), lastTool(p.calls["B"][1]); !strings.Contains(a, "eski") || !strings.Contains(b, "yeni") {
		t.Fatalf("A saw %q, B saw %q", a, b)
	}
}
