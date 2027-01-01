package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/syhgorath/agatha/internal/llm"
)

func archiveStore(t *testing.T, sessions ...Session) *Store {
	t.Helper()
	s, err := Open(context.Background(), filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	for _, se := range sessions {
		se.TraceID, se.WorkspacePath = se.ID, "/w"
		if err := s.CreateSession(context.Background(), se); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func ids(list []SessionInfo, err error) (out string) {
	if err != nil {
		return err.Error()
	}
	for _, s := range list {
		out += s.ID + " "
	}
	return out
}

func TestArchive(t *testing.T) {
	ctx := context.Background()
	s := archiveStore(t, Session{ID: "a", Status: StatusPaused}, Session{ID: "calisan"}, Session{ID: "alt", ParentID: "a", Status: StatusCompleted})
	before, _ := s.Session(ctx, "a")
	if err := s.SetArchived(ctx, "a", true); err != nil {
		t.Fatal(err)
	}
	if l, a := ids(s.ListSessions(ctx, 0)), ids(s.ListArchived(ctx, 0)); l != "calisan " || a != "a " {
		t.Errorf("list = %q archive = %q", l, a)
	}
	if after, _ := s.Session(ctx, "a"); !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Error("archiving extended the resume window")
	}
	for id, want := range map[string]error{"calisan": ErrSessionActive, "yok": ErrNoSession, "alt": ErrNoSession} {
		if err := s.SetArchived(ctx, id, true); !errors.Is(err, want) {
			t.Errorf("archive %s = %v, want %v", id, err, want)
		}
		if _, err := s.DeleteSession(ctx, id); !errors.Is(err, want) {
			t.Errorf("delete %s = %v, want %v", id, err, want)
		}
	}
	// Sürdürülen oturum çalışırken gizli kalmaz.
	if err := s.ClaimSession(ctx, "a", 1, "x"); err != nil {
		t.Fatal(err)
	}
	if a := ids(s.ListArchived(ctx, 0)); a != "" {
		t.Errorf("a resumed session is still archived: %q", a)
	}
}

func TestDeleteTakesTheWholeFamily(t *testing.T) {
	ctx := context.Background()
	done := StatusCompleted
	s := archiveStore(t, Session{ID: "ana", Status: done}, Session{ID: "alt", ParentID: "ana", Status: done}, Session{ID: "torun", ParentID: "alt", Status: done}, Session{ID: "öbür", Status: done})
	for _, id := range []string{"ana", "alt", "öbür"} {
		if err := s.SaveMessages(ctx, id, []llm.Message{{Role: llm.RoleSystem, Content: "s"}, {Role: llm.RoleUser, Content: "istek " + id}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.AddMemory(ctx, "/w", "not", "ana"); err != nil {
		t.Fatal(err)
	}
	gone, err := s.DeleteSession(ctx, "ana")
	if err != nil || len(gone) != 3 {
		t.Fatalf("deleted %v, %v", gone, err)
	}
	if l := ids(s.ListSessions(ctx, 0)); l != "öbür " {
		t.Errorf("left = %q", l)
	}
	var n int
	s.DB().QueryRow(`SELECT COUNT(*) FROM messages`).Scan(&n)
	if n != 2 {
		t.Errorf("%d messages left, want 2", n)
	}
	if notes, _ := s.ListMemory(ctx, "/w", 0); len(notes) != 1 {
		t.Error("project memory was deleted with the session")
	}
	if m, err := s.FirstMessage(ctx, "öbür"); err != nil || m.Content != "istek öbür" {
		t.Errorf("first message = %+v, %v", m, err)
	}
	if m, err := s.FirstMessage(ctx, "ana"); err != nil || m.Content != "" {
		t.Errorf("first message of a deleted session = %+v, %v", m, err)
	}
}

func TestUsageIncludesSubAgentsPerModel(t *testing.T) {
	ctx := context.Background()
	s := archiveStore(t, Session{ID: "a"}, Session{ID: "alt", ParentID: "a"}, Session{ID: "torun", ParentID: "alt"}, Session{ID: "baska"})
	for i, u := range []TokenUsage{{SessionID: "a", Model: "küçük", PromptTokens: 10, CompletionTokens: 1}, {SessionID: "alt", Model: "büyük", PromptTokens: 100},
		{SessionID: "torun", Model: "küçük", PromptTokens: 20}, {SessionID: "baska", Model: "küçük", PromptTokens: 9999}} {
		u.ID = string(rune('0' + i))
		if err := s.RecordTokenUsage(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	if u, err := s.Usage(ctx, "a"); err != nil || len(u) != 2 || u[0] != (ModelUsage{"büyük", 100}) || u[1] != (ModelUsage{"küçük", 31}) {
		t.Errorf("usage = %+v, %v", u, err)
	}
	if u, err := s.Usage(ctx, "yok"); err != nil || len(u) != 0 {
		t.Errorf("unknown session = %+v, %v", u, err)
	}
}
