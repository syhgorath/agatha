package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/security"
)

const spawnTask = `{"task":"oku ve raporla"}`

// spawnSession, spawn_subagent'ı kayıtlı bir ana oturum kurar. Ana oturum ve
// alt ajan aynı sıralı modeli paylaşır: çağrılar p.calls'ta sırayla görünür.
type spawnSession struct {
	*fakeTools
	spawn *SpawnTool
}

func (s *spawnSession) Definitions() []llm.ToolDef {
	return append(s.fakeTools.Definitions(), s.spawn.Definition())
}

func (s *spawnSession) Execute(ctx context.Context, name, args string) (string, error) {
	if name == SpawnToolName {
		return s.spawn.Execute(ctx, args)
	}
	return s.fakeTools.Execute(ctx, name, args)
}

func (s *spawnSession) Assess(name, args string) security.Assessment {
	if name == SpawnToolName {
		return s.spawn.Assess(args)
	}
	return s.fakeTools.Assess(name, args)
}

func newSpawnEngine(p llm.Provider, child Executor, cfg Config) *Engine {
	s := &spawnSession{fakeTools: &fakeTools{outputs: map[string]string{"read_file": "ana"}}}
	e := New(p, s, nil, cfg)
	s.spawn = NewSpawnTool(e, child)
	return e
}

func childTools() *fakeTools {
	return &fakeTools{outputs: map[string]string{"read_file": "GIZLI-ICERIK", "list_dir": "a.go\nb.go\nv1.2/\n(not)\n"}}
}

func parseReport(t *testing.T, msg string) SubAgentReport {
	t.Helper()
	i, j := strings.Index(msg, "{"), strings.LastIndex(msg, "}")
	var r SubAgentReport
	if i < 0 || json.Unmarshal([]byte(msg[i:j+1]), &r) != nil {
		t.Fatalf("no report in %q", msg)
	}
	return r
}

func TestSubAgentHasCleanContextAndReturnsOnlyAReport(t *testing.T) {
	p := &scriptedProvider{replies: []llm.Message{
		toolCall("s", SpawnToolName, spawnTask),
		toolCall("r", "read_file", `{"path":"./a.go"}`), // alt ajan
		toolCall("q", "read_file", `{"path":"a.go"}`),   // alt ajan: aynı dosya
		final("Bulgular:\n- a.go:1 X var\n- Y yok"),     // alt ajan
		final("bitti"),
	}}
	e := newSpawnEngine(p, childTools(), Config{ProjectMemory: "eski not", SystemPrompt: "ANA"})
	res, err := e.Run(context.Background(), "ana istek")
	if err != nil || res.Answer != "bitti" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	child := p.calls[1]
	if len(child) != 2 || child[0].Content != subAgentPrompt || child[1].Content != "oku ve raporla" {
		t.Fatalf("sub-agent context not clean: %+v", child)
	}
	last := p.calls[4]
	r := parseReport(t, lastTool(last))
	if r.Status != "success" || !slices.Equal(r.Summary, []string{"a.go:1 X var", "Y yok"}) || !slices.Equal(r.FilesRead, []string{"a.go"}) || len(r.ModifiedFiles) != 0 {
		t.Fatalf("report = %+v", r)
	}
	for _, m := range last {
		if strings.Contains(m.Content, "GIZLI-ICERIK") {
			t.Fatal("sub-agent's file content leaked into the main context")
		}
	}
	if res.Usage.TotalTokens != 5*5 {
		t.Fatalf("usage = %+v, want the sub-agent's calls included", res.Usage)
	}
}

// Alt ajan ne yazabilir ne komut çalıştırabilir ne de alt ajan başlatabilir.
func TestSubAgentCannotEscalate(t *testing.T) {
	tools := childTools()
	tools.outputs["edit_file"] = "yazildi"
	p := &scriptedProvider{replies: []llm.Message{
		toolCall("s", SpawnToolName, spawnTask),
		toolCall("e", "edit_file", "ok"), toolCall("n", SpawnToolName, spawnTask), toolCall("r", "read_file", `{"path":"a"}`), final("- a"),
		final("bitti"),
	}}
	e := newSpawnEngine(p, tools, Config{Approver: approveAll{}})
	if _, err := e.Run(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(tools.executed, []string{`read_file {"path":"a"}`}) {
		t.Fatalf("sub-agent executed %v", tools.executed)
	}
}

func TestSubAgentReportWithoutReadingIsDiscarded(t *testing.T) {
	p := &scriptedProvider{replies: []llm.Message{
		toolCall("s", SpawnToolName, spawnTask),
		toolCall("l", "list_dir", `{"path":"aralik/"}`), final("- her şey yolunda"), final("- her şey yolunda"),
		final("bitti"),
	}}
	if _, err := newSpawnEngine(p, childTools(), Config{}).Run(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	if m := lastMessage(&scriptedProvider{calls: p.calls[:4]}); !strings.Contains(m.Content, "have not opened any file") {
		t.Fatalf("sub-agent not asked to read: %+v", m)
	}
	msg := lastTool(p.calls[4])
	if r := parseReport(t, msg); r.Status != "failed" || len(r.Summary) != 0 || strings.Contains(msg, "yolunda") || !strings.Contains(msg, "ERROR: ") {
		t.Fatalf("invented report accepted: %s", msg)
	}
}

// Raporda anılan ama açılmamış dosyalar bir kez geri çevrilir; model ısrar
// ederse ana ajan hangi dosyaların okunmadığını görür.
func TestSubAgentUnreadCitationsAreFlagged(t *testing.T) {
	run := func(replies ...llm.Message) (SubAgentReport, *scriptedProvider) {
		p := &scriptedProvider{replies: append([]llm.Message{toolCall("s", SpawnToolName, spawnTask),
			toolCall("l", "list_dir", `{"path":"./x"}`), toolCall("r", "read_file", `{"path":"x/a.go"}`)}, replies...)}
		if _, err := newSpawnEngine(p, childTools(), Config{}).Run(context.Background(), "x"); err != nil {
			t.Fatal(err)
		}
		return parseReport(t, lastTool(p.calls[len(p.calls)-1])), p
	}
	both := final("- a.go:1 A\n- x/b.go: B, fmt.Println kullanır")
	r, p := run(both, both, final("bitti"))
	if r.Status != "success" || !slices.Equal(r.UnreadCited, []string{"x/b.go"}) {
		t.Fatalf("report = %+v", r)
	}
	if m := lastMessage(&scriptedProvider{calls: p.calls[:5]}); !strings.Contains(m.Content, "did not open: x/b.go.") {
		t.Fatalf("sub-agent not told: %+v", m)
	}
	if r, p := run(both, toolCall("r2", "read_file", `{"path":"x/b.go"}`), both, final("bitti")); len(r.UnreadCited) != 0 || len(p.calls) != 7 {
		t.Fatalf("report after reading = %+v, calls = %d", r, len(p.calls))
	}
	if r, p := run(final("- a.go:1 A, v1.2 klasörü var"), final("bitti")); len(r.UnreadCited) != 0 || len(p.calls) != 5 {
		t.Fatalf("supported report questioned: %+v, calls = %d", r, len(p.calls))
	}
}

func TestSubAgentStepLimitIsReportedAsFailure(t *testing.T) {
	replies := []llm.Message{toolCall("s", SpawnToolName, spawnTask)}
	for i := range SubAgentMaxSteps {
		replies = append(replies, toolCall("r", "read_file", fmt.Sprintf(`{"path":"f%d"}`, i)))
	}
	p := &scriptedProvider{replies: append(replies, final("bitti"))}
	res, err := newSpawnEngine(p, childTools(), Config{MaxSteps: 40}).Run(context.Background(), "x")
	if err != nil || res.Answer != "bitti" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if r := parseReport(t, lastTool(p.calls[len(p.calls)-1])); r.Status != "failed" || !strings.Contains(r.Error, ErrMaxSteps.Error()) || len(r.FilesRead) != SubAgentMaxSteps {
		t.Fatalf("report = %+v", r)
	}
}

func TestSubAgentBudget(t *testing.T) {
	for _, c := range []struct{ budget, spent, want int }{
		{0, 0, 30000}, {100000, 0, 30000}, {100000, 50000, 15000}, {10000, 0, 3000}, {9999, 0, 0}, {10000, 20000, 0},
	} {
		e := New(nil, nil, nil, Config{TokenBudget: c.budget})
		e.spent = c.spent
		if got, err := e.subAgentBudget(); got != c.want || (err == nil) != (c.want > 0) {
			t.Errorf("budget %d spent %d: got %d, %v; want %d", c.budget, c.spent, got, err, c.want)
		}
	}
}

func TestSubAgentTokensSetting(t *testing.T) {
	for _, c := range []struct {
		budget, limit int
		plan          bool
		want          int
	}{{0, 60000, false, 60000}, {300000, 60000, false, 60000}, {100000, 60000, false, 30000}, {100000, 60000, true, 60000}, {100000, 5000, true, 5000}, {50000, 60000, true, 50000}} {
		e := New(nil, nil, nil, Config{TokenBudget: c.budget, SubAgentTokens: c.limit})
		e.planRun = c.plan
		if got, err := e.subAgentBudget(); err != nil || got != c.want {
			t.Errorf("%+v: got %d, %v", c, got, err)
		}
	}
}

// bigProvider, her çağrıda çok token bildirir.
type bigProvider struct {
	scriptedProvider
	tokens int
}

func (b *bigProvider) Complete(ctx context.Context, m []llm.Message, d []llm.ToolDef) (*llm.Completion, error) {
	c, err := b.scriptedProvider.Complete(ctx, m, d)
	if err == nil {
		c.Usage = llm.Usage{PromptTokens: b.tokens, CompletionTokens: 1, TotalTokens: b.tokens + 1}
	}
	return c, err
}

// Alt ajanın harcaması ana bütçeden düşer ve alt ajan kendi payını aşamaz.
func TestSubAgentSpendingCountsAgainstTheSession(t *testing.T) {
	p := &bigProvider{tokens: 4000}
	p.replies = []llm.Message{toolCall("s", SpawnToolName, spawnTask),
		toolCall("r", "read_file", `{"path":"a"}`), final("bitti")}
	e := newSpawnEngine(p, childTools(), Config{TokenBudget: 30000}) // pay: (30000-4001)*0.3 = 7799
	res, err := e.Run(context.Background(), "x")
	if err != nil || len(p.calls) != 3 {
		t.Fatalf("res=%+v err=%v calls=%d, want the sub-agent stopped after one call", res, err, len(p.calls))
	}
	if r := parseReport(t, lastTool(p.calls[2])); r.Status != "failed" || !strings.Contains(r.Error, ErrTokenBudget.Error()) {
		t.Fatalf("report = %+v", r)
	}
	if e.spent < 3*4000 {
		t.Fatalf("spent = %d, sub-agent's tokens not counted", e.spent)
	}
}

func TestSubAgentCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	p := &cancelProvider{cancel: cancel}
	p.replies = []llm.Message{toolCall("s", SpawnToolName, spawnTask), final("- a"), final("bitti")}
	_, err := newSpawnEngine(p, childTools(), Config{}).Run(ctx, "x")
	if !errors.Is(err, context.Canceled) || len(p.calls) != 2 {
		t.Fatalf("err=%v calls=%d", err, len(p.calls))
	}
}

type cancelProvider struct {
	scriptedProvider
	cancel func()
}

func (c *cancelProvider) Complete(ctx context.Context, m []llm.Message, d []llm.ToolDef) (*llm.Completion, error) {
	out, err := c.scriptedProvider.Complete(ctx, m, d)
	if len(c.calls) == 2 { // alt ajanın ilk çağrısı
		c.cancel()
	}
	return out, err
}

func TestSpawnArgs(t *testing.T) {
	tool := NewSpawnTool(New(nil, nil, nil, Config{}), nil)
	for args, ok := range map[string]bool{
		spawnTask: true, `{"task":"x","profile":"read-only"}`: true,
		`{"task":" "}`: false, `{}`: false, `{`: false, `{"task":"x","profile":"workspace-write"}`: false,
	} {
		if a := tool.Assess(args); (a.Err == nil) != ok {
			t.Errorf("%s: err = %v", args, a.Err)
		}
	}
}

// Yazma profili yalnızca destek varken sunulur ve kabul edilir.
func TestSpawnWriteProfileNeedsSupport(t *testing.T) {
	tool := NewSpawnTool(New(nil, nil, nil, Config{}), nil)
	if d := fmt.Sprint(tool.Definition()); strings.Contains(d, profileWrite) {
		t.Error("write profile offered without support")
	}
	tool.Write = &WriteSupport{}
	if d := fmt.Sprint(tool.Definition()); !strings.Contains(d, profileWrite) {
		t.Error("write profile not offered")
	}
	if a := tool.Assess(writeTask); a.Err != nil {
		t.Error(a.Err)
	}
	if a := tool.Assess(`{"task":"x","profile":"admin"}`); a.Err == nil {
		t.Error("unknown profile accepted")
	}
}

func TestReportItems(t *testing.T) {
	long := strings.Repeat("ş", maxReportItemRunes+1)
	for _, c := range []struct {
		in   string
		want []string
	}{
		{"giriş\n- a\n  devam\n* b\n1. c", []string{"a devam", "b", "c"}},
		{"- a\n  - alt", []string{"a alt"}},
		{"tek satır", []string{"tek satır"}},
		{"- 1\n- 2\n- 3\n- 4\n- 5\n- 6\n- 7", []string{"1", "2", "3", "4", "5; 6; 7"}},
		{"- " + long, []string{long[:len(long)-2] + " …"}},
	} {
		if got := reportItems(c.in); !slices.Equal(got, c.want) {
			t.Errorf("reportItems(%.40q) = %q, want %q", c.in, got, c.want)
		}
	}
}
