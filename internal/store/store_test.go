package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/syhgorath/agatha/internal/events/types"
)

func open(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "nested", "agatha.db")
	s, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, path
}

func TestOpenAppliesPragmasAndMigrations(t *testing.T) {
	s, path := open(t)
	ctx := context.Background()

	var mode string
	s.DB().QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode)
	var fk, busy int
	s.DB().QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fk)
	s.DB().QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&busy)
	if mode != "wal" || fk != 1 || busy != 5000 {
		t.Fatalf("pragmas: journal=%s fk=%d busy=%d", mode, fk, busy)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Fatalf("db perm = %o", info.Mode().Perm())
	}

	// İkinci açılış migration'ı tekrar uygulamamalı.
	s.Close()
	s2, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	var n int
	s2.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_migrations").Scan(&n)
	if n != 6 {
		t.Fatalf("schema_migrations rows = %d, want 6", n)
	}
}

func TestRecords(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	if err := s.CreateSession(ctx, Session{ID: "s1", TraceID: "s1", ModelProfile: "qwen", WorkspacePath: "/w"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSessionStatus(ctx, "s1", StatusCompleted); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.SessionStatus(ctx, "s1"); st != StatusCompleted {
		t.Fatalf("status = %s", st)
	}
	if err := s.SetSessionStatus(ctx, "nope", StatusCompleted); err == nil {
		t.Fatal("unknown session should fail")
	}
	if err := s.SetSessionStatus(ctx, "s1", "bogus"); err == nil {
		t.Fatal("CHECK constraint should reject unknown status")
	}

	code := 0
	if err := s.RecordToolCall(ctx, ToolCall{ID: "t1", SessionID: "s1", Tool: "bash_exec", ArgsJSON: `{"command":"go test"}`, ExitCode: &code, Duration: 1500 * time.Millisecond},
		&Approval{ID: "a1", Decision: "approved", Actor: "user", Scope: "once"}); err != nil {
		t.Fatal(err)
	}
	var hash string
	var dur int
	s.DB().QueryRowContext(ctx, "SELECT args_hash, duration_ms FROM tool_calls WHERE id='t1'").Scan(&hash, &dur)
	if len(hash) != 64 || dur != 1500 {
		t.Fatalf("hash=%q dur=%d", hash, dur)
	}

	// Onay eklenemezse araç çağrısı da yazılmamalı (tek işlem).
	err := s.RecordToolCall(ctx, ToolCall{ID: "t2", SessionID: "s1", Tool: "edit_file", ArgsJSON: "{}"},
		&Approval{ID: "a2", Decision: "maybe", Actor: "user", Scope: "once"})
	if err == nil {
		t.Fatal("invalid approval decision should fail")
	}
	var n int
	s.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM tool_calls WHERE id='t2'").Scan(&n)
	if n != 0 {
		t.Fatal("tool call written although its approval failed")
	}

	// Yabancı anahtar: olmayan oturuma kayıt yazılamaz.
	if err := s.RecordToolCall(ctx, ToolCall{ID: "t3", SessionID: "ghost", Tool: "x", ArgsJSON: "{}"}, nil); err == nil {
		t.Fatal("foreign key not enforced")
	}

	if err := s.RecordTokenUsage(ctx, TokenUsage{ID: "u1", SessionID: "s1", Model: "m", Provider: "ollama", PromptTokens: 10, CompletionTokens: 2}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordCheckpoint(ctx, Checkpoint{ID: "c1", SessionID: "s1", GitRef: "refs/agentd/checkpoints/s1/1", Reason: "step 1"}); err != nil {
		t.Fatal(err)
	}

	ev := types.Envelope{ID: "e1", SessionID: "s1", TraceID: "s1", Version: 1, Timestamp: time.Now(), Kind: types.KindStateChanged,
		Payload: types.StateChanged{From: types.StateIdle, To: types.StateThinking, Step: 1}}
	for i := 0; i < 2; i++ { // idempotent
		if err := s.RecordEvent(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	var payload string
	s.DB().QueryRowContext(ctx, "SELECT COUNT(*), payload_json FROM events").Scan(&n, &payload)
	if n != 1 || !strings.Contains(payload, `"to":"THINKING"`) {
		t.Fatalf("events n=%d payload=%s", n, payload)
	}
}

func TestConcurrentWrites(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	s.CreateSession(ctx, Session{ID: "s", TraceID: "s", ModelProfile: "m", WorkspacePath: "/"})
	var wg sync.WaitGroup
	errs := make(chan error, 100)
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs <- s.RecordTokenUsage(ctx, TokenUsage{ID: fmt.Sprintf("u%d", i), SessionID: "s", Model: "m", Provider: "p"})
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestListAndRecover(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	mk := func(id, status string, pid int, started string) {
		t.Helper()
		if err := s.CreateSession(ctx, Session{ID: id, TraceID: id, ModelProfile: "m", WorkspacePath: "/w", OwnerPID: pid, OwnerStarted: started}); err != nil {
			t.Fatal(err)
		}
		if status != StatusActive {
			if err := s.SetSessionStatus(ctx, id, status); err != nil {
				t.Fatal(err)
			}
		}
	}
	mk("live", StatusActive, 100, "T100")
	mk("dead-active", StatusActive, 200, "T200")
	mk("dead-paused", StatusPaused, 300, "T300")
	mk("recycled", StatusActive, 100, "OLD") // aynı PID, farklı başlangıç zamanı
	mk("no-owner", StatusActive, 0, "")
	mk("done", StatusCompleted, 200, "T200")

	alive := func(pid int, started string) bool { return pid == 100 && started == "T100" }
	rep, err := s.Recover(ctx, alive)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(rep.Skipped) != "[live]" {
		t.Fatalf("skipped = %v", rep.Skipped)
	}
	want := map[string]string{"live": StatusActive, "dead-active": StatusFailed, "dead-paused": StatusAbandoned,
		"recycled": StatusFailed, "no-owner": StatusFailed, "done": StatusCompleted}
	for id, st := range want {
		if got, _ := s.SessionStatus(ctx, id); got != st {
			t.Errorf("%s: status %s, want %s", id, got, st)
		}
	}
	list, err := s.ListSessions(ctx, 2)
	if err != nil || len(list) != 2 {
		t.Fatalf("list = %v err = %v", list, err)
	}
}

// Çöken bir alt ajan sürdürülebilir sayılmaz ve oturum listesinde görünmez.
func TestRecoverFailsInterruptedSubAgent(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, se := range []Session{{ID: "ana", OwnerPID: 1}, {ID: "alt", ParentID: "ana", OwnerPID: 1}} {
		if err := s.CreateSession(ctx, se); err != nil {
			t.Fatal(err)
		}
	}
	if list, _ := s.ListSessions(ctx, 0); len(list) != 1 || list[0].ID != "ana" {
		t.Fatalf("list = %+v", list)
	}
	rep, err := s.Recover(ctx, func(int, string) bool { return false })
	if err != nil || len(rep.Resumable) != 0 {
		t.Fatalf("report = %+v err = %v", rep, err)
	}
	if st, _ := s.SessionStatus(ctx, "alt"); st != StatusFailed {
		t.Fatalf("sub-agent status = %s", st)
	}
}

// Regresyon: sonu sıfırla biten bir zaman, hemen ardından gelenden yeni
// sayılıyor, "son plan" ya da "son konsey" ara sıra yanlış seçiliyordu.
func TestTimestampsSortAsText(t *testing.T) {
	base := time.Date(2027, 1, 1, 19, 26, 19, 0, time.UTC)
	times := []time.Duration{0, 1, 207_200_000, 207_210_000, 207_210_001, 999_999_999, time.Second}
	for i, d := range times {
		now := base.Add(d)
		if back, err := time.Parse(time.RFC3339Nano, ts(now)); err != nil || !back.Equal(now) {
			t.Errorf("%s reads back as %v, %v", ts(now), back, err)
		}
		if i > 0 && ts(base.Add(times[i-1])) >= ts(now) {
			t.Errorf("%s is not before %s", ts(base.Add(times[i-1])), ts(now))
		}
	}
}
