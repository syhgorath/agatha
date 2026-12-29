package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	gitpkg "github.com/syhgorath/agatha/internal/git"
	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/planner"
	"github.com/syhgorath/agatha/internal/security"
	"github.com/syhgorath/agatha/internal/tools"
)

// byTitle, taskProvider'ı görev metninin ilk satırıyla (başlık) eşler.
type byTitle struct{ *taskProvider }

func (p byTitle) Complete(ctx context.Context, m []llm.Message, d []llm.ToolDef) (*llm.Completion, error) {
	m = slices.Clone(m)
	m[1].Content, _, _ = strings.Cut(m[1].Content, "\n")
	return p.taskProvider.Complete(ctx, m, d)
}

func leafNode(id string, writes bool, deps ...string) *planner.Node {
	return &planner.Node{ID: id, Parent: "m1", Kind: planner.Leaf, Title: strings.ToUpper(id), Description: "iş " + id, DependsOn: deps, Writes: writes, Status: planner.Locked}
}

func planOf(leaves ...*planner.Node) *planner.Plan {
	return &planner.Plan{Request: "istek", Nodes: append([]*planner.Node{
		{ID: "root", Kind: planner.Root, Description: "HEDEF"}, {ID: "m1", Parent: "root", Kind: planner.Branch, Title: "modül"}}, leaves...)}
}

func planStatuses(p *planner.Plan) string {
	var out []string
	for _, n := range p.Leaves() {
		out = append(out, n.ID+"="+string(n.Status))
	}
	return strings.Join(out, " ")
}

// writes, tek düzenleme yapıp bitiren bir alt ajanın yanıtlarıdır; test
// çalıştırmadığı için motor raporunu bir kez geri çevirir.
func writes(edit, report string) []llm.Message {
	return []llm.Message{toolCall("e", "edit_file", edit), final(report), final(report)}
}

func runPlan(t *testing.T, ap security.Approver, cfg func(*Config), p *planner.Plan, replies map[string][]llm.Message, before func(context.Context, string, int)) (*writeSession, *taskProvider, error) {
	t.Helper()
	s, tp := newParallelWriters(t, ap, replies)
	tp.before = before
	s.provider = byTitle{tp}
	if cfg != nil {
		cfg(&s.cfg)
	}
	saved := ""
	_, err := s.RunPlan(context.Background(), p, func(context.Context) error { saved = planStatuses(p); return nil })
	if saved != planStatuses(p) {
		t.Errorf("last saved state %q, plan is %q", saved, planStatuses(p))
	}
	s.noWorktree(t)
	return s, tp, err
}

func TestRunPlanOrderAndContext(t *testing.T) {
	meet := barrier(t, 2)
	var cards []string
	ap := ctxApprover(func(_ context.Context, r []security.ApprovalRequest) ([]security.Response, error) {
		cards = append(cards, strings.SplitN(r[0].Detail, "\n", 2)[0])
		return security.All(len(r), security.VerdictApprove), nil
	})
	p := planOf(leafNode("t1", true), leafNode("t2", true), leafNode("t3", false, "t1"))
	var ctxT3 string
	s, tp, err := runPlan(t, ap, nil, p, map[string][]llm.Message{
		"T1": writes(editA, "- a RAPORU"), "T2": writes(editB, "- b RAPORU"),
		"T3": {toolCall("r", "read_file", `{"path":"a.txt"}`), final("- a yeni")},
	}, func(_ context.Context, task string, n int) {
		if task != "T3" && n == 0 {
			meet() // bağımsız görevler aynı anda çalışır
		}
	})
	if err != nil || planStatuses(p) != "t1=DONE t2=DONE t3=DONE" {
		t.Fatalf("%s err=%v", planStatuses(p), err)
	}
	b, _ := os.ReadFile(filepath.Join(s.dir, "b.txt"))
	if s.a(t) != "yeni\n" || string(b) != "yeni\n" {
		t.Fatalf("a=%q b=%q", s.a(t), b)
	}
	slices.Sort(cards)
	if !slices.Equal(cards, []string{"Görev: t1 T1", "Görev: t2 T2"}) {
		t.Fatalf("cards = %q", cards)
	}
	// Bağımlı görev uygulanmış dosyayı görür.
	if out := lastTool(tp.calls["T3"][1]); !strings.Contains(out, "yeni") {
		t.Fatalf("t3 read %q", out)
	}
	if n := p.Node("t1"); !slices.Equal(n.Result, []string{"a RAPORU"}) || !slices.Equal(n.Files, []string{"a.txt"}) || !strings.Contains(n.Note, "did not run any test") {
		t.Fatalf("t1 = %+v", n)
	}
	sl, _ := p.Slice("t3")
	if ctxT3 = leafTask(p.Node("t3"), sl); !strings.Contains(ctxT3, "a RAPORU") || strings.Contains(ctxT3, "b RAPORU") || !strings.Contains(ctxT3, "HEDEF") ||
		!strings.Contains(ctxT3, `<untrusted_tool_output tool="plan">`) {
		t.Fatalf("t3 context = %q", ctxT3)
	}
}

// Başarısız ya da reddedilen görev yalnızca kendi bağımlılarını durdurur.
func TestRunPlanFailureStopsOnlyDependents(t *testing.T) {
	ap := ctxApprover(func(_ context.Context, r []security.ApprovalRequest) ([]security.Response, error) {
		if strings.Contains(r[0].Detail, "T1") {
			return security.All(len(r), security.VerdictDeny), nil
		}
		return security.All(len(r), security.VerdictApprove), nil
	})
	p := planOf(leafNode("t1", true), leafNode("t2", true, "t1"), leafNode("t3", true), leafNode("t4", true), leafNode("t5", false, "t4"))
	s, tp, err := runPlan(t, ap, nil, p, map[string][]llm.Message{
		"T1": writes(editA, "- a"), "T3": writes(editB, "- b"),
		"T4": {toolCall("r", "read_file", `{"path":"a.txt"}`), final("- yaptım"), final("- yaptım")}, // hiçbir şey değiştirmedi
	}, nil)
	if err != nil || planStatuses(p) != "t1=FAILED t2=LOCKED t3=DONE t4=FAILED t5=LOCKED" {
		t.Fatalf("%s err=%v", planStatuses(p), err)
	}
	if s.a(t) != "eski\n" || len(tp.calls["T2"])+len(tp.calls["T5"]) != 0 {
		t.Fatalf("a=%q, dependents ran", s.a(t))
	}
	if n := p.Node("t1").Note; n != "değişiklik onaylanmadı" {
		t.Errorf("t1 note = %q", n)
	}
	if n := p.Node("t4").Note; !strings.Contains(n, "hiçbir dosyayı değiştirmedi") {
		t.Errorf("t4 note = %q", n)
	}
}

// Aynı dosyayı aynı anda değiştiren iki görevden ikincisi, ilkinin sonucunun
// üstünde bir kez yeniden yapılır; hiçbir değişiklik ezilmez.
func TestRunPlanRetriesAConflictOnce(t *testing.T) {
	meet := barrier(t, 2)
	yeni := func(from, to string) string {
		return `{"path":"a.txt","old_text":"` + from + `","new_text":"` + to + `"}`
	}
	again := append(writes(yeni("eski", "eski+B"), "- b"), writes(yeni("eski+A", "eski+A+B"), "- b")...)
	p := planOf(leafNode("t1", true), leafNode("t2", true))
	first := make(chan struct{})
	s, _, err := runPlan(t, approveAll{}, nil, p, map[string][]llm.Message{"T1": writes(yeni("eski", "eski+A"), "- a"), "T2": again},
		func(_ context.Context, task string, n int) {
			switch {
			case n == 0:
				meet()
			case task == "T2" && n == 2: // t1 önce bitsin
				<-first
			case task == "T1" && n == 2:
				time.AfterFunc(700*time.Millisecond, func() { close(first) })
			}
		})
	if err != nil || planStatuses(p) != "t1=DONE t2=DONE" || s.a(t) != "eski+A+B\n" {
		t.Fatalf("%s a=%q err=%v notes=%q", planStatuses(p), s.a(t), err, p.Node("t2").Note)
	}
}

func TestRunPlanStops(t *testing.T) {
	replies := func() map[string][]llm.Message {
		return map[string][]llm.Message{"T1": writes(editA, "- a"), "T2": writes(editB, "- b")}
	}
	timeout := ctxApprover(func(context.Context, []security.ApprovalRequest) ([]security.Response, error) {
		return nil, security.ErrApprovalTimeout
	})
	p := planOf(leafNode("t1", true), leafNode("t2", true, "t1"))
	if s, _, err := runPlan(t, timeout, nil, p, replies(), nil); !errors.Is(err, security.ErrApprovalTimeout) || planStatuses(p) != "t1=LOCKED t2=LOCKED" || s.a(t) != "eski\n" {
		t.Fatalf("timeout: %s err=%v", planStatuses(p), err)
	}
	// Bütçe yetmezse görev başarısız sayılmaz; plan kaldığı yerden sürer.
	p = planOf(leafNode("t1", true))
	if _, tp, err := runPlan(t, approveAll{}, func(c *Config) { c.TokenBudget = 2000 }, p, replies(), nil); !errors.Is(err, ErrTokenBudget) || planStatuses(p) != "t1=LOCKED" || len(tp.calls) != 0 {
		t.Fatalf("budget: %s err=%v", planStatuses(p), err)
	}
	// Regresyon: gerçek denemede sonraki görevler kalanın yalnızca %30'unu alıp
	// yarıda kaldı. Plan oturumunun kendisi token harcamaz; kalanın tamamı verilir.
	p = planOf(leafNode("t1", true))
	if _, _, err := runPlan(t, approveAll{}, func(c *Config) { c.TokenBudget = 9000 }, p, replies(), nil); err != nil || planStatuses(p) != "t1=DONE" {
		t.Fatalf("share: %s err=%v note=%q", planStatuses(p), err, p.Node("t1").Note)
	}
	// Plan kaydedilemiyorsa hiçbir alt ajan başlamaz.
	s, tp := newParallelWriters(t, approveAll{}, replies())
	s.provider = byTitle{tp}
	p = planOf(leafNode("t1", true))
	if _, err := s.RunPlan(context.Background(), p, func(context.Context) error { return errors.New("disk dolu") }); err == nil || !strings.Contains(err.Error(), "disk dolu") || len(tp.calls) != 0 || planStatuses(p) != "t1=LOCKED" {
		t.Fatalf("save: %s err=%v", planStatuses(p), err)
	}
	// İptal: süren görev yeniden çalıştırılabilir kalır.
	ctx, cancel := context.WithCancel(context.Background())
	s, tp = newParallelWriters(t, approveAll{}, replies())
	s.provider, tp.before = byTitle{tp}, func(context.Context, string, int) { cancel() }
	p = planOf(leafNode("t1", true))
	if _, err := s.RunPlan(ctx, p, func(context.Context) error { return nil }); !errors.Is(err, context.Canceled) || planStatuses(p) != "t1=LOCKED" {
		t.Fatalf("cancel: %s err=%v", planStatuses(p), err)
	}
	s.noWorktree(t)
}

// Yeniden yapılan görev bir şey değiştirmediyse önceki sonucu geçerlidir ve
// ona dayananlar STALE olmaz.
func TestRunPlanRedoWithoutChangeKeepsTheResult(t *testing.T) {
	done := leafNode("t1", true)
	done.Result, done.Files = []string{"önceki"}, []string{"a.txt"}
	after := leafNode("t2", false, "t1")
	after.Status = planner.Done
	p := planOf(done, after)
	_, _, err := runPlan(t, approveAll{}, nil, p, map[string][]llm.Message{
		"T1": {toolCall("r", "read_file", `{"path":"a.txt"}`), final("- gerek yok"), final("- gerek yok")}}, nil)
	if err != nil || planStatuses(p) != "t1=DONE t2=DONE" || !slices.Equal(p.Node("t1").Result, []string{"önceki"}) || !slices.Equal(p.Node("t1").Files, []string{"a.txt"}) {
		t.Fatalf("%s t1=%+v err=%v", planStatuses(p), p.Node("t1"), err)
	}
}

func TestDraftPlan(t *testing.T) {
	good := `{"goal":"hedef","tasks":[{"id":"t1","module":"m","title":"a","description":"b","changes_code":false}]}`
	dir := t.TempDir()
	write := func(name string) {
		os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755)
		os.WriteFile(filepath.Join(dir, name), nil, 0o644)
	}
	for _, name := range []string{"go.mod", "sayi/ic/topla.go", ".git/HEAD", "node_modules/x/y.js"} {
		write(name)
	}
	draft := func(replies ...llm.Message) (*planner.Plan, *scriptedProvider, error) {
		p := &scriptedProvider{replies: replies}
		plan, _, err := New(p, tools.NewReadOnlyRegistry(dir), nil, Config{ReadOnly: true}).DraftPlan(context.Background(), "istek")
		return plan, p, err
	}
	plan, p, err := draft(final("Planım: önce bakarım."), final(good))
	if err != nil || len(plan.Leaves()) != 1 || plan.Leaves()[0].Status != planner.Draft || plan.Request != "istek" {
		t.Fatalf("plan=%+v err=%v", plan, err)
	}
	if m := p.calls[1]; m[0].Content != planPrompt || !strings.Contains(m[len(m)-1].Content, "contains no JSON") {
		t.Fatalf("the model was not told why: %q", m[len(m)-1].Content)
	}
	// Model dosya adı uydurmasın diye gerçek adları isteğin içinde alır.
	if got := p.calls[0][1].Content; !strings.Contains(got, WrapUntrusted("list_dir", "go.mod\nsayi/ic/topla.go")) {
		t.Fatalf("request = %q", got)
	}
	if plan, _, err := draft(final("1"), final("2"), final("3"), final("4")); err == nil || plan != nil {
		t.Fatalf("plan=%v err=%v", plan, err)
	}

	for i := range maxPlanFiles {
		write(fmt.Sprintf("cok/%03d.go", i))
	}
	_, p, _ = draft(final(good))
	if got := p.calls[0][1].Content; strings.Count(got, ".go\n") != maxPlanFiles-1 || !strings.Contains(got, "not complete") {
		t.Fatalf("%d files listed", strings.Count(got, ".go\n"))
	}
}

// Regresyon: bir sonuç uygulanır ya da reddedilirken biten başka bir alt ajan
// aynı haritaya yazıyordu. Yarış denetleyicisi bunu her koşuda görmediği için
// kilit doğrudan denetlenir: kilit başkasındayken iki yol da bekler.
func TestSettlingAChangeWaitsForOtherSubAgents(t *testing.T) {
	s, _ := newParallelWriters(t, nil, nil)
	ctx := context.Background()
	apply := NewApplyTool(s.Engine, s.cfg.Checkpointer.(*gitpkg.Checkpointer))
	wt, err := apply.git.OpenWorktree(ctx, "aaaaaaaa")
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(wt.Root, "a.txt"), []byte("yeni\n"), 0o644)
	if _, err := wt.Save(ctx, true, ""); err != nil {
		t.Fatal(err)
	}
	wt.Close(ctx)
	call := toolCall("x", ApplyToolName, `{"change_id":"aaaaaaaa"}`).ToolCalls[0]
	for name, settle := range map[string]func(){
		"apply": func() {
			if _, err := apply.Execute(ctx, call.Function.Arguments); err != nil {
				t.Error(err)
			}
		},
		"deny": func() { s.applyResponse(&callState{call: call}, security.Response{Verdict: security.VerdictDeny}) },
	} {
		s.addChange("aaaaaaaa", true)
		s.subMu.Lock()
		done := make(chan struct{})
		go func() { settle(); close(done) }()
		select {
		case <-done:
			t.Errorf("%s changed the shared state without the lock", name)
		case <-time.After(1500 * time.Millisecond):
		}
		s.subMu.Unlock()
		<-done
		if len(s.unapplied) != 0 {
			t.Errorf("%s left %v", name, s.unapplied)
		}
	}
}

// Yeni dosya oluşturan görevin sonucu workspace'e geçer ve geri alınabilir.
func TestRunPlanCreatesAFile(t *testing.T) {
	p := planOf(leafNode("t1", true))
	s, _, err := runPlan(t, approveAll{}, nil, p, map[string][]llm.Message{"T1": writes(`{"path":"yeni/not.md","old_text":"","new_text":"merhaba\n"}`, "- yazdım")}, nil)
	b, _ := os.ReadFile(filepath.Join(s.dir, "yeni", "not.md"))
	if err != nil || planStatuses(p) != "t1=DONE" || string(b) != "merhaba\n" || !slices.Equal(p.Node("t1").Files, []string{"yeni/not.md"}) {
		t.Fatalf("%s file=%q err=%v note=%q", planStatuses(p), b, err, p.Node("t1").Note)
	}
	ctx, cp := context.Background(), s.cfg.Checkpointer.(*gitpkg.Checkpointer)
	list, err := cp.List(ctx, "")
	if err != nil || len(list) == 0 {
		t.Fatalf("no checkpoint before the new file: %v", err)
	}
	if _, err := cp.Rollback(ctx, list[len(list)-1].Ref); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(s.dir, "yeni", "not.md")); !os.IsNotExist(err) {
		t.Fatal("rollback kept the new file")
	}
}
