package engine

import (
	"context"
	"strings"
	"testing"

	"github.com/syhgorath/agatha/internal/llm"
)

type points struct{ reasons []string }

func (p *points) Create(ctx context.Context, reason string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	p.reasons = append(p.reasons, reason)
	return reason, nil
}

func (*points) Rollback(context.Context, string) ([]string, error) { return nil, nil }

// cancelAt, n. model çağrısında oturumu iptal eder.
type cancelAt struct {
	*scriptedProvider
	n      int
	cancel func()
}

func (p cancelAt) Complete(ctx context.Context, m []llm.Message, d []llm.ToolDef) (*llm.Completion, error) {
	if len(p.calls)+1 == p.n {
		p.cancel()
		return nil, ctx.Err()
	}
	return p.scriptedProvider.Complete(ctx, m, d)
}

// Bitiş hali, yalnızca bir şey değişmiş olabilecekse ve oturum nasıl biterse
// bitsin saklanır.
func TestTheEndOfAChangingSessionIsKept(t *testing.T) {
	edit, done := toolCall("1", "edit_file", "README.md"), llm.Message{Role: llm.RoleAssistant, Content: "bitti"}
	for name, tc := range map[string]struct {
		first    llm.Message
		isolated bool
		cancelAt int
		want     string
	}{
		"edit":      {first: edit, want: "step 1,session end"},
		"read only": {first: toolCall("1", "read_file", "a")},
		"sub-agent": {first: edit, isolated: true, want: "step 1"},
		"cancelled": {first: edit, cancelAt: 2, want: "step 1,session end"},
	} {
		ctx, cancel := context.WithCancel(context.Background())
		cp := &points{}
		p := cancelAt{&scriptedProvider{replies: []llm.Message{tc.first, done, done, done}}, tc.cancelAt, cancel}
		e := New(p, &fakeTools{outputs: map[string]string{"edit_file": "done", "read_file": "x"}}, nil,
			Config{Approver: approveAll{}, Checkpointer: cp, isolated: tc.isolated})
		_, err := e.Run(ctx, "x")
		cancel()
		if got := strings.Join(cp.reasons, ","); got != tc.want || (err != nil) != (tc.cancelAt > 0) {
			t.Errorf("%s: %q, want %q (err=%v)", name, got, tc.want, err)
		}
	}
}
