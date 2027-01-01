package daemon_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/syhgorath/agatha/internal/daemon"
	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/store"
)

func save(t *testing.T, e *env, id, ws, model, request string) {
	t.Helper()
	ctx := context.Background()
	if err := e.store.CreateSession(ctx, store.Session{ID: id, TraceID: id, WorkspacePath: ws, ModelProfile: model, Status: store.StatusCompleted}); err != nil {
		t.Fatal(err)
	}
	if err := e.store.SaveMessages(ctx, id, []llm.Message{{Role: llm.RoleUser, Content: request}}); err != nil {
		t.Fatal(err)
	}
}

func TestSearchSessions(t *testing.T) {
	e := startDaemon(t, slow)
	save(t, e, "gorev", "/gizli/api", "qwen3:8b", "GÖREV İÇİN ışığı düzelt "+strings.Repeat("uzun ", 60)+"kuyruk")
	save(t, e, "baska", "/gizli/o\u0308deme", "qwen3:14b", "testleri çalıştır") // macOS'un ayrık yazdığı ö
	save(t, e, "arsiv", "/gizli/api", "qwen3:8b", "eski görev")
	if err := e.store.SetArchived(context.Background(), "arsiv", true); err != nil {
		t.Fatal(err)
	}
	find := func(q string, archived bool) (out string) {
		for _, s := range ask(t, e, daemon.Message{Type: daemon.TypeList, Query: q, Archived: archived}).Sessions {
			out += s.ID + " "
		}
		return out
	}
	for q, want := range map[string]string{
		"görev": "gorev ", "gorev": "gorev ", "ISIGI": "gorev ", "için": "gorev ", "İÇİN": "gorev ",
		"kuyruk": "gorev ", // listede görünen başlığın dışında kalan kelime
		"ödeme":  "baska ", "14b": "baska ", "API düzelt": "gorev ", "api çalıştır": "", "gizli": "", "yok": "", "  ": "baska gorev ",
	} {
		if got := find(q, false); got != want {
			t.Errorf("%q = %q, want %q", q, got, want)
		}
	}
	if got := find("gorev", true); got != "arsiv " {
		t.Errorf("archive = %q", got)
	}
}

// Çalışan oturum da aramaya uyar.
func TestSearchFiltersLiveSessions(t *testing.T) {
	e := startDaemon(t, slow)
	c, id := start(t, e)
	until(t, c, daemon.TypeApprovalRequest)
	for q, want := range map[string]int{"yap": 1, "olmayan": 0} {
		if s := ask(t, e, daemon.Message{Type: daemon.TypeList, Query: q}).Sessions; len(s) != want || (want == 1 && (s[0].ID != id || !s[0].Live)) {
			t.Errorf("%q = %+v", q, s)
		}
	}
}

// Liste son 50 oturumu gösterir; daha eskisi aranarak bulunur.
func TestSearchReachesPastTheList(t *testing.T) {
	e := startDaemon(t, slow)
	save(t, e, "eski", "/w", "m", "aranan")
	time.Sleep(time.Millisecond)
	for i := range 50 {
		if i == 49 {
			if m := ask(t, e, daemon.Message{Type: daemon.TypeList}); m.Cut || len(m.Sessions) != 50 {
				t.Fatalf("exactly full list: cut=%v n=%d", m.Cut, len(m.Sessions))
			}
		}
		save(t, e, fmt.Sprint("yeni", i), "/w", "m", "iş")
	}
	if m := ask(t, e, daemon.Message{Type: daemon.TypeList}); !m.Cut || len(m.Sessions) != 50 {
		t.Errorf("list: cut=%v n=%d", m.Cut, len(m.Sessions))
	}
	if m := ask(t, e, daemon.Message{Type: daemon.TypeList, Query: "aranan"}); m.Cut || len(m.Sessions) != 1 || m.Sessions[0].ID != "eski" {
		t.Errorf("search: cut=%v %+v", m.Cut, m.Sessions)
	}
}
