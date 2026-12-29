package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/planner"
	"github.com/syhgorath/agatha/internal/security"
	"github.com/syhgorath/agatha/internal/tools"
)

// Modül adıyla yazılan yol, onay kartında ve sonuçta gerçek dosyadır.
func TestPackagePathsReachTheRealFile(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "a"), 0o755)
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module uzun\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "a", "a.txt"), []byte("eski\n"), 0o644)
	var cards []string
	ap := ctxApprover(func(_ context.Context, r []security.ApprovalRequest) ([]security.Response, error) {
		cards = append(cards, r[0].Summary)
		return security.All(len(r), security.VerdictApprove), nil
	})
	p := &scriptedProvider{replies: []llm.Message{
		toolCall("1", "read_file", `{"path":"uzun/a/a.txt"}`),
		toolCall("2", "edit_file", `{"path":"uzun/a/a.txt","old_text":"yok","new_text":"y"}`),
		toolCall("3", "edit_file", `{"path":"uzun/a/a.txt","old_text":"eski","new_text":"yeni"}`),
		final("bitti"), final("bitti"),
	}}
	e := New(p, tools.NewWorkspaceRegistry(dir), nil, Config{Approver: ap, Workspace: dir})
	if _, err := e.Run(context.Background(), "düzelt"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "a", "a.txt")); string(b) != "yeni\n" {
		t.Errorf("file = %q", b)
	}
	if len(cards) != 1 || !strings.Contains(cards[0], "edit_file a/a.txt") {
		t.Errorf("cards = %q", cards)
	}
	notes := 0
	for _, m := range e.messages {
		if m.Role == llm.RoleTool && strings.Contains(m.Content, `"a/a.txt" was used`) {
			notes++
		}
		for _, c := range m.ToolCalls {
			if !strings.Contains(c.Function.Arguments, "uzun/a/a.txt") {
				t.Errorf("the conversation was rewritten: %s", c.Function.Arguments)
			}
		}
	}
	if notes != 3 {
		t.Errorf("%d notes, want 3", notes)
	}
}

// Çevirme yetki denetiminden önce yapılır: kilitli sözleşmeye modül adıyla
// da yazılamaz.
func TestPackagePathCannotBypassALockedContract(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "docs"), 0o755)
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module uzun\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "docs", "api.md"), []byte("eski\n"), 0o644)
	p := &scriptedProvider{replies: []llm.Message{
		toolCall("1", "edit_file", `{"path":"uzun/docs/api.md","old_text":"eski","new_text":"yeni"}`), final("bitti"), final("bitti"),
	}}
	scope := scopedTools{Executor: tools.NewWorkspaceRegistry(dir), role: planner.Backend, locked: []string{"docs/api.md"}}
	e := New(p, scope, nil, Config{Approver: approveAll{}, Workspace: dir})
	if _, err := e.Run(context.Background(), "düzelt"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "docs", "api.md")); string(b) != "eski\n" {
		t.Errorf("the locked contract was changed: %q", b)
	}
	if out := e.messages[3].Content; !strings.Contains(out, "locked contract") {
		t.Errorf("result = %q", out)
	}
}
