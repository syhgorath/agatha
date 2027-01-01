package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/security"
	"github.com/syhgorath/agatha/internal/tools"
)

// Okuma, düzenleme ve sürdürme gerçek araçlarla: kullanıcının arada yazdığı
// satır kalır, modele yeniden okuması söylenir.
func TestUserChangesSurviveTheSession(t *testing.T) {
	const before = "package a\n\nfunc F(x int) int {\n\ty := x + 1\n\treturn y\n}\n"
	after := strings.Replace(before, "\treturn y\n", "\ty *= 2 // kullanıcı\n\treturn y\n", 1)
	edit := toolCall("e", "edit_file", `{"path":"a.go","old_text":"func F(x int) int {\n\ty := x + 1","new_text":"func F(x int) int {\n\ty := x + 3\n\treturn y\n}"}`)
	read := toolCall("r", "read_file", `{"path":"a.go"}`)

	for _, resumed := range []bool{false, true} {
		dir := t.TempDir()
		file := filepath.Join(dir, "a.go")
		os.WriteFile(file, []byte(before), 0o644)
		approve := approverFunc(func(r []security.ApprovalRequest) ([]security.Response, error) {
			os.WriteFile(file, []byte(after), 0o644) // kullanıcı kart açıkken dosyayı kaydeder
			return security.All(len(r), security.VerdictApprove), nil
		})
		p := &scriptedProvider{replies: []llm.Message{read, edit, final("bitti")}}
		if resumed {
			p.replies = []llm.Message{edit, final("bitti")}
		}
		e := New(p, tools.NewWorkspaceRegistry(dir), nil, Config{Approver: approve, Workspace: dir, MaxSteps: 5})
		if resumed {
			os.WriteFile(file, []byte(after), 0o644)
			e.Resume(context.Background(), []llm.Message{{Role: llm.RoleSystem, Content: "s"}, {Role: llm.RoleUser, Content: "F'i düzelt"}, read,
				{Role: llm.RoleTool, ToolCallID: "r", Content: before}}, "")
		} else {
			e.Run(context.Background(), "F'i düzelt")
		}
		if b, _ := os.ReadFile(file); string(b) != after {
			t.Errorf("resumed=%v: the user's file was changed:\n%s", resumed, b)
		}
		told := false
		for _, m := range e.messages {
			told = told || m.Role == llm.RoleTool && strings.Contains(m.Content, "ERROR: ") && strings.Contains(m.Content, "read_file again")
		}
		if !told {
			t.Errorf("resumed=%v: the model was not told to read again", resumed)
		}
	}
}
