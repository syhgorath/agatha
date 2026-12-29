package engine

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/planner"
	"github.com/syhgorath/agatha/internal/security"
	"github.com/syhgorath/agatha/internal/tools"
)

// signalProvider, her çağrının sinyallerini kaydeder.
type signalProvider struct {
	scriptedProvider
	got []llm.Signals
}

func (p *signalProvider) Complete(ctx context.Context, m []llm.Message, d []llm.ToolDef) (*llm.Completion, error) {
	p.got = append(p.got, llm.SignalsFrom(ctx))
	return p.scriptedProvider.Complete(ctx, m, d)
}

// Takılan iş, testler geçene kadar güçlü modelde kalır; ayrı dosyalardaki
// başarısız düzenlemeler birlikte sayılır.
func TestStuckLastsUntilTheTestsPass(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"a.txt", "b.txt"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("eski\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	edit := func(f, old string) [2]string {
		return [2]string{"edit_file", `{"path":"` + f + `","old_text":"` + old + `","new_text":"yeni"}`}
	}
	p := &signalProvider{scriptedProvider: scriptedProvider{replies: []llm.Message{
		calls(edit("a.txt", "yok"), edit("b.txt", "yok")),
		calls(edit("a.txt", "eski"), edit("b.txt", "eski")),
		toolCall("t1", "cmd", `"go test ./a"`), // düşer
		toolCall("t2", "cmd", `"go test ./b"`), // geçer ama a hâlâ kırık
		toolCall("t3", "cmd", `"go test ./..."`),
		final("bitti"),
	}}}
	tools := &editAndCheck{Executor: tools.NewWorkspaceRegistry(dir), checks: checkTools{results: []error{errExit, nil, nil}}}
	if _, err := New(p, tools, nil, Config{Approver: approveAll{}}).Run(context.Background(), "düzelt"); err != nil {
		t.Fatal(err)
	}
	var got []bool
	for _, s := range p.got {
		got = append(got, s.Stuck)
	}
	if want := []bool{false, true, true, true, true, false}; !slices.Equal(got, want) {
		t.Errorf("stuck = %v, want %v", got, want)
	}
}

// editAndCheck, gerçek dosya araçlarını checkTools'un sahte komutlarıyla birleştirir.
type editAndCheck struct {
	Executor
	checks checkTools
	ran    []string
}

func (e *editAndCheck) Assess(name, args string) security.Assessment {
	if name == "cmd" {
		return e.checks.Assess(name, strings.Trim(args, `"`)) // argüman geçerli JSON olsun diye tırnaklıdır
	}
	return e.Executor.Assess(name, args)
}

func (e *editAndCheck) Execute(ctx context.Context, name, args string) (string, error) {
	if name == "cmd" {
		e.ran = append(e.ran, args)
		return e.checks.Execute(ctx, name, strings.Trim(args, `"`))
	}
	return e.Executor.Execute(ctx, name, args)
}

func TestSignals(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("eski\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := &signalProvider{scriptedProvider: scriptedProvider{replies: []llm.Message{
		toolCall("1", "edit_file", `{"path":"a.txt","old_text":"yok","new_text":"b"}`),
		toolCall("2", "edit_file", `{"path":"a.txt","old_text":"yok2","new_text":"b"}`),
		toolCall("3", "edit_file", `{"path":"a.txt","old_text":"eski","new_text":"yeni"}`),
		toolCall("4", "read_file", `{bozuk`),
		{Role: llm.RoleAssistant},
		toolCall("5", "read_file", `{"path":"a.txt"}`),
		final("bitti"), final("bitti"),
	}}}
	e := New(p, tools.NewWorkspaceRegistry(dir), nil, Config{Tag: llm.TagSecurity, Approver: approveAll{}, Workspace: dir})
	if _, err := e.Run(context.Background(), "düzelt"); err != nil {
		t.Fatal(err)
	}
	want := [][2]int{{0, 0}, {1, 1}, {2, 2}, {0, 3}, {1, 2}, {2, 2}, {0, 1}} // başarısızlık, son düzenlemeler
	if p.got[1].Stuck || !p.got[2].Stuck || !p.got[3].Stuck || !p.got[6].Stuck {
		t.Errorf("stuck must start at the second failure and outlive it: %+v", p.got)
	}
	for i, w := range want {
		s := p.got[i]
		if s.Failures != w[0] || s.RecentEdits != w[1] || s.Tag != llm.TagSecurity || s.Tokens == 0 {
			t.Errorf("call %d: %+v, want failures/edits %v", i+1, s, w)
		}
	}
}

// Denetçi ve mimar görevleri güçlü modele, kod görevleri varsayılana gider.
func TestPlanRolesSetTheTag(t *testing.T) {
	code, check := leafNode("t1", true), leafNode("t2", false, "t1")
	code.Role, check.Role = planner.Backend, planner.Reviewer
	var mu sync.Mutex
	tags := map[string]string{}
	_, _, err := runPlan(t, approveAll{}, nil, planOf(code, check), map[string][]llm.Message{
		"T1": writes(editA, "- a"), "T2": {toolCall("r", "read_file", `{"path":"a.txt"}`), final("APPROVED\n- tamam")},
	}, func(ctx context.Context, task string, _ int) {
		mu.Lock()
		defer mu.Unlock()
		tags[task] = llm.SignalsFrom(ctx).Tag
	})
	if err != nil || len(tags) != 2 || tags["T1"] != "" || tags["T2"] != llm.TagSecurity {
		t.Fatalf("tags=%q err=%v", tags, err)
	}
}
