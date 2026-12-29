package engine

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/planner"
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
