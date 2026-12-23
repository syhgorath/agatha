package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/syhgorath/agatha/internal/llm"
)

func sampleHistory() []llm.Message {
	return []llm.Message{
		{Role: llm.RoleSystem, Content: "sys"},
		{Role: llm.RoleUser, Content: "görev"},
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "c1", Type: "function",
			Function: llm.FunctionCall{Name: "edit_file", Arguments: `{"path":"a.go"}`}}}},
		{Role: llm.RoleTool, ToolCallID: "c1", Content: "ok"},
	}
}

func mkSession(t *testing.T, s *Store, id, status string, pid int, started string, readOnly bool) {
	t.Helper()
	ctx := context.Background()
	if err := s.CreateSession(ctx, Session{ID: id, TraceID: id, ModelProfile: "m", WorkspacePath: "/w/" + id,
		OwnerPID: pid, OwnerStarted: started, ReadOnly: readOnly}); err != nil {
		t.Fatal(err)
	}
	if status != StatusActive {
		if err := s.SetSessionStatus(ctx, id, status); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSaveAndLoadMessages(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	mkSession(t, s, "s1", StatusActive, 1, "T", false)
	h := sampleHistory()
	if err := s.SaveMessages(ctx, "s1", h); err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadMessages(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", h) {
		t.Fatalf("round trip:\n%+v\nwant\n%+v", got, h)
	}
	// Sıkıştırma geçmişi kısaltır: kayıt eklenmez, değiştirilir.
	if err := s.SaveMessages(ctx, "s1", h[:2]); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.LoadMessages(ctx, "s1"); len(got) != 2 {
		t.Fatalf("after shrink: %d messages, want 2", len(got))
	}
}

func TestLoadForResume(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	alive := func(pid int, started string) bool { return pid == 100 && started == "T100" }
	mkSession(t, s, "ok", StatusPaused, 200, "T200", true)
	mkSession(t, s, "failed", StatusFailed, 0, "", false)
	mkSession(t, s, "done", StatusCompleted, 0, "", false)
	mkSession(t, s, "owned", StatusPaused, 100, "T100", false)
	mkSession(t, s, "empty", StatusPaused, 200, "T200", false)
	for _, id := range []string{"ok", "failed", "done", "owned"} {
		if err := s.SaveMessages(ctx, id, sampleHistory()); err != nil {
			t.Fatal(err)
		}
	}

	ri, err := s.LoadForResume(ctx, "ok", alive)
	if err != nil || ri.Workspace != "/w/ok" || !ri.ReadOnly || ri.Model != "m" || len(ri.Messages) != 4 {
		t.Fatalf("ri=%+v err=%v", ri, err)
	}
	if _, err := s.LoadForResume(ctx, "failed", alive); err != nil {
		t.Fatalf("failed sessions are resumable: %v", err)
	}
	for id, why := range map[string]string{"done": "status is completed", "owned": "still owned",
		"empty": "no stored conversation", "nope": "no session"} {
		_, err := s.LoadForResume(ctx, id, alive)
		if !errors.Is(err, ErrNotResumable) || !strings.Contains(err.Error(), why) {
			t.Errorf("%s: err = %v, want %q", id, err, why)
		}
	}
	if st, _ := s.SessionStatus(ctx, "ok"); st != StatusPaused {
		t.Fatalf("LoadForResume must not change status, got %s", st)
	}
}

// Aynı oturumu iki süreç birden sürdüremez: sahiplenme atomiktir.
func TestClaimSessionIsExclusive(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	mkSession(t, s, "p", StatusPaused, 200, "T200", false)
	if err := s.ClaimSession(ctx, "p", 300, "T300"); err != nil {
		t.Fatal(err)
	}
	if err := s.ClaimSession(ctx, "p", 400, "T400"); !errors.Is(err, ErrNotResumable) {
		t.Fatalf("second claim err = %v", err)
	}
	list, _ := s.ListSessions(ctx, 0)
	if len(list) != 1 || list[0].Status != StatusActive || list[0].OwnerPID != 300 || list[0].OwnerStarted != "T300" {
		t.Fatalf("after claim: %+v", list)
	}
	mkSession(t, s, "c", StatusCompleted, 0, "", false)
	if err := s.ClaimSession(ctx, "c", 300, "T300"); !errors.Is(err, ErrNotResumable) {
		t.Fatalf("completed session claimed: %v", err)
	}
}

// Faz 3b: geçmişi kayıtlı, sahibi ölmüş oturumlar kapatılmaz, sürdürülebilir kalır.
func TestRecoverKeepsSessionsWithHistoryResumable(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	alive := func(int, string) bool { return false }
	mkSession(t, s, "crashed", StatusActive, 200, "T200", false)
	mkSession(t, s, "paused", StatusPaused, 200, "T200", false)
	mkSession(t, s, "stale", StatusPaused, 200, "T200", false)
	mkSession(t, s, "old-active", StatusActive, 200, "T200", false)
	for _, id := range []string{"crashed", "paused", "stale", "old-active"} {
		if err := s.SaveMessages(ctx, id, sampleHistory()); err != nil {
			t.Fatal(err)
		}
	}
	old := ts(time.Now().Add(-ResumeWindow - time.Hour))
	for _, id := range []string{"stale", "old-active"} {
		if _, err := s.DB().ExecContext(ctx, `UPDATE sessions SET updated_at = ? WHERE id = ?`, old, id); err != nil {
			t.Fatal(err)
		}
	}
	var pausedUpdated string
	s.DB().QueryRowContext(ctx, `SELECT updated_at FROM sessions WHERE id = 'paused'`).Scan(&pausedUpdated)

	rep, err := s.Recover(ctx, alive)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"crashed": StatusPaused, "paused": StatusPaused, "stale": StatusAbandoned, "old-active": StatusAbandoned}
	for id, st := range want {
		if got, _ := s.SessionStatus(ctx, id); got != st {
			t.Errorf("%s: %s, want %s", id, got, st)
		}
	}
	if fmt.Sprint(len(rep.Resumable), len(rep.Abandoned), len(rep.Failed)) != "2 2 0" {
		t.Fatalf("report = %+v", rep)
	}
	// Zaten duraklatılmış oturumun süresi her açılışta uzamamalı.
	var after string
	s.DB().QueryRowContext(ctx, `SELECT updated_at FROM sessions WHERE id = 'paused'`).Scan(&after)
	if after != pausedUpdated {
		t.Fatalf("recover refreshed updated_at of a paused session: %s → %s", pausedUpdated, after)
	}
	if _, err := s.LoadForResume(ctx, "crashed", alive); err != nil {
		t.Fatalf("crashed session not resumable after recover: %v", err)
	}
}

// Konuşma geçmişi (dosya içerikleri) WAL dosyasına da yazılır; o da yalnızca
// sahibine okunabilir olmalı.
func TestDatabaseSidecarFilesArePrivate(t *testing.T) {
	s, path := open(t)
	mkSession(t, s, "x", StatusActive, 1, "T", false)
	if err := s.SaveMessages(context.Background(), "x", sampleHistory()); err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, f := range []string{path, path + "-wal", path + "-shm"} {
		info, err := os.Stat(f)
		if err != nil {
			continue
		}
		checked++
		if perm := info.Mode().Perm(); perm&0o077 != 0 {
			t.Errorf("%s mode %o, want owner-only", f, perm)
		}
	}
	if checked < 2 {
		t.Fatalf("expected the WAL sidecar to exist while open, checked %d files", checked)
	}
}

func TestProjectMemory(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	var ids []string
	for i := 0; i < 3; i++ {
		id, err := s.AddMemory(ctx, "/a", fmt.Sprintf("not %d", i), "s1")
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if _, err := s.AddMemory(ctx, "/b", "başka proje", ""); err != nil {
		t.Fatal(err)
	}
	got, _ := s.ListMemory(ctx, "/a", 2) // en yeni 2, eskiden yeniye
	if len(got) != 2 || got[0].Note != "not 1" || got[1].Note != "not 2" || got[1].SessionID != "s1" {
		t.Fatalf("list = %+v", got)
	}
	// Başka workspace'in notu silinemez.
	if err := s.DeleteMemory(ctx, "/b", ids[0]); err == nil {
		t.Fatal("deleted a note of another workspace")
	}
	if err := s.DeleteMemory(ctx, "/a", ids[0]); err != nil {
		t.Fatal(err)
	}
	if n, err := s.ClearMemory(ctx, "/a"); err != nil || n != 2 {
		t.Fatalf("clear = %d %v", n, err)
	}
	if b, _ := s.ListMemory(ctx, "/b", 0); len(b) != 1 {
		t.Fatalf("other workspace affected: %+v", b)
	}
}
