package store

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/syhgorath/agatha/internal/llm"
)

// Yarıda kalan oturum aynı hedefle sürdürülür.
func TestGoalSurvivesForResume(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.CreateSession(ctx, Session{ID: "a", WorkspacePath: "/w", Status: StatusFailed}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveMessages(ctx, "a", []llm.Message{{Role: llm.RoleUser, Content: "x"}}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"", "go test ./...", ""} {
		if err := s.SetSessionGoal(ctx, "a", want); err != nil {
			t.Fatal(err)
		}
		ri, err := s.LoadForResume(ctx, "a", func(int, string) bool { return false })
		if err != nil || ri.Goal != want {
			t.Errorf("goal = %q, want %q (%v)", ri.Goal, want, err)
		}
	}
}
