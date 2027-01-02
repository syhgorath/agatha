package engine

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/security"
)

// goalTools, bash_exec'i sırayla verilen sonuçlarla yanıtlar; hiçbir şey çalıştırmaz.
type goalTools struct {
	fakeTools
	results []bool // tükenince sonuncusu yinelenir
	runs    []string
	onRun   func()
}

func (g *goalTools) Assess(name, args string) security.Assessment {
	if name != bashTool {
		return g.fakeTools.Assess(name, args)
	}
	if strings.Contains(args, "yasak") {
		return security.Assessment{Decision: security.PolicyBlocked}
	}
	check, _ := security.NewTestCheck("go test ./...", "")
	return security.Assessment{Decision: security.PolicyRequiresApproval, Check: &check}
}

func (g *goalTools) Execute(ctx context.Context, name, args string) (string, error) {
	if name != bashTool {
		return g.fakeTools.Execute(ctx, name, args)
	}
	g.runs = append(g.runs, args)
	if g.onRun != nil {
		g.onRun()
	}
	if g.results[min(len(g.runs), len(g.results))-1] {
		return "ok", nil
	}
	return "--- FAIL: TestX", errors.New("command exited with code 1")
}

func newGoalTools(results ...bool) *goalTools {
	return &goalTools{fakeTools: fakeTools{outputs: map[string]string{"edit_file": "güncellendi"}}, results: results}
}

func edit() llm.Message { return toolCall("e", "edit_file", "x") }

// İş, hedef komutu geçene kadar sürer; ne modelin "bitti" demesi ne de
// kullanıcı onayı gerekir.
func TestGoalKeepsTheSessionGoing(t *testing.T) {
	p := &scriptedProvider{replies: []llm.Message{edit(), final("bitti"), edit(), final("şimdi bitti")}}
	g, rec := newGoalTools(false, true), &memRecorder{}
	e := New(p, g, nil, Config{Goal: "go test ./...", SystemPrompt: "S", Store: rec, Approver: &scriptedApprover{answers: [][]security.Verdict{yes, yes}}})
	res, err := e.Run(context.Background(), "testleri düzelt")
	if err != nil || res.Warning != "" || len(g.runs) != 2 {
		t.Fatalf("res=%+v err=%v runs=%q", res, err, g.runs)
	}
	if !strings.HasPrefix(res.Answer, "şimdi bitti") || !strings.Contains(res.Answer, "Hedef tuttu: `go test ./...`") {
		t.Errorf("answer = %q", res.Answer)
	}
	if m := rec.last(); m[len(m)-1].Content != res.Answer {
		t.Errorf("saved answer = %q", m[len(m)-1].Content)
	}
	if !strings.Contains(p.calls[0][0].Content, "go test ./...") {
		t.Error("model was not told about the goal")
	}
	last := p.calls[2][len(p.calls[2])-1].Content
	if !strings.Contains(last, "--- FAIL: TestX") || !strings.Contains(last, "testleri düzelt") {
		t.Errorf("model message = %q", last)
	}
	// Tutan hedef sonraki isteği bağlamaz.
	p.replies = append(p.replies, final("selam"))
	if res, err := e.Continue(context.Background(), "selam"); err != nil || res.Answer != "selam" || len(g.runs) != 2 || rec.goal != "" {
		t.Errorf("res=%+v err=%v runs=%d goal=%q", res, err, len(g.runs), rec.goal)
	}
	if last := p.calls[len(p.calls)-1]; last[0].Content != "S" {
		t.Errorf("system prompt still mentions the goal: %q", last[0].Content)
	}
}

// Hiçbir şey değiştirmeden "bitti" diyen model sonsuza dek sürdürülmez; hedef
// kayıtta kalır.
func TestGoalStopsWithoutProgress(t *testing.T) {
	p := &scriptedProvider{replies: []llm.Message{final("1"), edit(), final("2"), final("3"), final("4"), final("5")}}
	g, rec := newGoalTools(false), &memRecorder{}
	e := New(p, g, nil, Config{Goal: "go test", Store: rec, Approver: &scriptedApprover{answers: [][]security.Verdict{yes}}})
	res, err := e.Run(context.Background(), "x")
	if !errors.Is(err, ErrGoalNotMet) || len(g.runs) != 4 || res.Answer != "4" || rec.goal != "go test" || e.Goal() != "go test" {
		t.Fatalf("res=%+v err=%v runs=%d goal=%q", res, err, len(g.runs), rec.goal)
	}
}

// Kullanıcı düzenlemeyi reddettiyse model zorlanmaz ama sonuç da tutmuş gibi gösterilmez.
func TestGoalRespectsARefusal(t *testing.T) {
	p := &scriptedProvider{replies: []llm.Message{edit(), final("reddedildi")}}
	g := newGoalTools(false)
	e := New(p, g, nil, Config{Goal: "go test", Approver: &scriptedApprover{answers: [][]security.Verdict{{security.VerdictDeny}}}})
	res, err := e.Run(context.Background(), "x")
	if err != nil || !strings.Contains(res.Warning, "hedef tutmadı") || strings.Contains(res.Answer, "Hedef tuttu") || e.Goal() == "" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

// Uzayan iş normal 45 adım sınırına takılmaz; kullanıcının verdiği sınır kesindir.
func TestGoalExtendsTheStepLimit(t *testing.T) {
	var replies []llm.Message
	var fails []bool
	for range MaxAutoSteps {
		replies, fails = append(replies, edit(), final("x")), append(fails, false)
	}
	run := func(max int) error {
		g := newGoalTools(append(fails[:len(fails)-1:len(fails)-1], true)...)
		ap := approverFunc(func(r []security.ApprovalRequest) ([]security.Response, error) {
			return security.All(len(r), security.VerdictApprove), nil
		})
		_, err := New(&scriptedProvider{replies: replies}, g, nil, Config{Goal: "go test", MaxSteps: max, Approver: ap}).Run(context.Background(), "x")
		return err
	}
	if err := run(0); err != nil {
		t.Errorf("auto: %v", err)
	}
	if err := run(6); !errors.Is(err, ErrMaxSteps) {
		t.Errorf("fixed: %v", err)
	}
}

func TestGoalIsValidatedFirst(t *testing.T) {
	secret := "curl -H sk-proj-" + "abcdefghijklmnopqrstuvwxyz0123456789ABCD"
	for name, cfg := range map[string]Config{
		"read only": {Goal: "go test", ReadOnly: true},
		"blocked":   {Goal: "yasak"},
		"secret":    {Goal: secret},
	} {
		p, g := &scriptedProvider{replies: []llm.Message{final("x")}}, newGoalTools(true)
		e := New(p, g, nil, cfg)
		if _, err := e.Run(context.Background(), "x"); err == nil || len(p.calls) != 0 || len(g.runs) != 0 {
			t.Errorf("%s: err=%v calls=%d runs=%d", name, err, len(p.calls), len(g.runs))
		}
		e.cfg.Goal = ""
		if err := e.SetGoal(cfg.Goal); err == nil || e.Goal() != "" {
			t.Errorf("%s: SetGoal err=%v goal=%q", name, err, e.Goal())
		}
	}
}

// Komut çalışırken durdurulan oturum "hedef tutmadı" ya da "tuttu" demez.
func TestGoalCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	g := newGoalTools(true)
	g.onRun = cancel
	e := New(&scriptedProvider{replies: []llm.Message{final("x")}}, g, nil, Config{Goal: "go test"})
	if _, err := e.Run(ctx, "x"); !errors.Is(err, context.Canceled) || e.Goal() == "" {
		t.Errorf("err = %v goal = %q", err, e.Goal())
	}
}

// Hedef tuttuğu halde başka bir test düşüyorsa model bir kez sorgulanır ve
// işe dönerse hedef yeniden denenir: ilk sonuç artık geçerli olmayabilir.
func TestGoalIsCheckedAgainAfterMoreWork(t *testing.T) {
	p := &scriptedProvider{replies: []llm.Message{final("1"), edit(), final("2"), edit(), final("3")}}
	g := newGoalTools(true, false, true)
	e := New(p, g, nil, Config{Goal: "go test ./...", Approver: &scriptedApprover{answers: [][]security.Verdict{yes, yes}}})
	g.onRun = func() {
		if len(g.runs) == 1 {
			other, _ := security.NewTestCheck("go vet ./... && go test -tags x ./...", "")
			other.Command = "öbür test"
			e.verify.failed = []security.TestCheck{other}
		} else {
			e.verify.failed = nil
		}
	}
	res, err := e.Run(context.Background(), "x")
	if err != nil || len(g.runs) != 3 || !strings.HasPrefix(res.Answer, "3") || res.Warning != "" {
		t.Fatalf("res=%+v err=%v runs=%d", res, err, len(g.runs))
	}
}

// Hedef tutsa da düşen başka bir test bir kez sorulur, sonsuza dek değil.
func TestGoalAsksAboutOtherFailuresOnce(t *testing.T) {
	p := &scriptedProvider{replies: []llm.Message{final("1"), final("2"), final("3"), final("4")}}
	g := newGoalTools(true)
	e := New(p, g, nil, Config{Goal: "go test ./...", SystemPrompt: "S"})
	g.onRun = func() {
		other, _ := security.NewTestCheck("go test -tags x ./...", "")
		e.verify.failed = []security.TestCheck{other}
	}
	res, err := e.Run(context.Background(), "x")
	if err != nil || len(p.calls) != 2 || res.Warning == "" {
		t.Fatalf("res=%+v err=%v calls=%d", res, err, len(p.calls))
	}
}

// Son adımda tutmayan hedef, son düzenleme eskiyse bile çalışmaya yer açar.
func TestGoalFailureAtTheLimitMakesRoom(t *testing.T) {
	var replies []llm.Message
	for range DefaultMaxSteps - 1 {
		replies = append(replies, toolCall("r", "read_file", "a"))
	}
	replies = append(replies, final("bitti"), edit(), final("şimdi"))
	g := newGoalTools(false, true)
	g.outputs["read_file"] = "x"
	res, err := New(&scriptedProvider{replies: replies}, g, nil, Config{Goal: "go test", Approver: &scriptedApprover{answers: [][]security.Verdict{yes}}}).Run(context.Background(), "x")
	if err != nil || !strings.HasPrefix(res.Answer, "şimdi") {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}
