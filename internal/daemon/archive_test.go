package daemon_test

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/syhgorath/agatha/internal/daemon"
	"github.com/syhgorath/agatha/internal/engine"
	"github.com/syhgorath/agatha/internal/events/types"
	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/store"
)

func ask(t *testing.T, e *env, m daemon.Message) daemon.Message {
	t.Helper()
	r, err := daemon.Request(e.socket, m)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func listed(t *testing.T, e *env, archived bool) (out string) {
	t.Helper()
	for _, s := range ask(t, e, daemon.Message{Type: daemon.TypeList, Archived: archived}).Sessions {
		out += s.ID + " "
	}
	return out
}

func TestManageAFinishedSession(t *testing.T) {
	e := startDaemon(t, slow)
	c, id := start(t, e)
	until(t, c, daemon.TypeApprovalRequest)
	for _, typ := range []string{daemon.TypeArchive, daemon.TypeDelete} {
		if r := ask(t, e, daemon.Message{Type: typ, SessionID: id}); r.Code != daemon.ErrCodeInUse {
			t.Errorf("%s while running = %+v", typ, r)
		}
	}
	ask(t, e, daemon.Message{Type: daemon.TypeArchive}) // bitenler: çalışana dokunmaz
	if s := ask(t, e, daemon.Message{Type: daemon.TypeList}).Sessions; len(s) != 1 || s[0].Title != "x'i 2 yap" || !s[0].Live {
		t.Fatalf("list = %+v", s)
	}
	approve(t, c, id)
	until(t, c, daemon.TypeResult)

	h := ask(t, e, daemon.Message{Type: daemon.TypeHistory, SessionID: id})
	var kinds []string
	for _, x := range h.History {
		kinds = append(kinds, x.Kind)
	}
	if strings.Join(kinds, " ") != "user tool answer" || h.Cut || h.History[2].Text != "bitti" {
		t.Errorf("history = %+v", h)
	}

	if len(h.Usage) != 1 || h.Usage[0].Model != "fake" || h.Usage[0].Tokens == 0 {
		t.Errorf("usage = %+v", h.Usage)
	}
	// Harcama, sonradan bağlanan kokpite de gelir.
	replay := dial(t, e)
	replay.Send(daemon.Message{Type: daemon.TypeAttach, SessionID: id, Replay: true})
	for spent := 0.0; spent == 0; {
		m, err := replay.Recv()
		if err != nil {
			t.Fatalf("no usage event: %v", err)
		}
		if m.Event != nil && m.Event.Kind == types.KindTokensUsed {
			spent = m.Event.Payload.(map[string]any)["spent"].(float64)
		}
	}

	ask(t, e, daemon.Message{Type: daemon.TypeArchive, SessionID: id})
	if l, a := listed(t, e, false), listed(t, e, true); l != "" || a != id+" " {
		t.Errorf("after archive: list = %q archive = %q", l, a)
	}
	ask(t, e, daemon.Message{Type: daemon.TypeUnarchive, SessionID: id})
	if l, a := listed(t, e, false), listed(t, e, true); l != id+" " || a != "" {
		t.Errorf("after unarchive: list = %q archive = %q", l, a)
	}
	if r := ask(t, e, daemon.Message{Type: daemon.TypeDelete, SessionID: id}); r.Type != daemon.TypeOK {
		t.Fatalf("delete = %+v", r)
	}
	// Bellekteki kopyası da gitmeli; yoksa silinen konuşma hâlâ açılırdı.
	for _, typ := range []string{daemon.TypeAttach, daemon.TypeHistory, daemon.TypeDelete, daemon.TypeArchive} {
		if r := ask(t, e, daemon.Message{Type: typ, SessionID: id, Replay: true}); r.Code != daemon.ErrCodeNotFound {
			t.Errorf("%s after delete = %+v", typ, r)
		}
	}
}

func TestArchiveFinishedKeepsWhatCanBeResumed(t *testing.T) {
	e := startDaemon(t, slow)
	ctx := context.Background()
	for id, status := range map[string]string{"bitti": store.StatusCompleted, "birakildi": store.StatusAbandoned, "durdu": store.StatusPaused, "yarim": store.StatusFailed, "tui": store.StatusCompleted} {
		se := store.Session{ID: id, TraceID: id, WorkspacePath: "/w", Status: status}
		if id == "tui" {
			se.OwnerPID, se.OwnerStarted = os.Getpid(), "başka süreç"
		}
		if err := e.store.CreateSession(ctx, se); err != nil {
			t.Fatal(err)
		}
	}
	ask(t, e, daemon.Message{Type: daemon.TypeArchive})
	a, l := listed(t, e, true), listed(t, e, false)
	if len(strings.Fields(a)) != 2 || !strings.Contains(a, "bitti") || !strings.Contains(a, "birakildi") || !strings.Contains(l, "tui") {
		t.Errorf("archive = %q list = %q", a, l)
	}
	if r := ask(t, e, daemon.Message{Type: daemon.TypeDelete, SessionID: "tui"}); r.Code != daemon.ErrCodeInUse {
		t.Errorf("a session open in another process was deleted: %+v", r)
	}
}

// Protokol satırı 1 MB'ı aşamaz: uzun geçmişin sonu gönderilir.
func TestLongHistoryIsCutToItsEnd(t *testing.T) {
	e := startDaemon(t, slow)
	ctx := context.Background()
	if err := e.store.CreateSession(ctx, store.Session{ID: "uzun", TraceID: "uzun", WorkspacePath: "/w", Status: store.StatusCompleted}); err != nil {
		t.Fatal(err)
	}
	msgs := []llm.Message{{Role: llm.RoleUser, Content: strings.Repeat("uzun istek ", 50)}}
	for range 40 {
		msgs = append(msgs, llm.Message{Role: llm.RoleAssistant, Content: strings.Repeat("<", 10000)}) // JSON'da 6 kat büyür
	}
	msgs = append(msgs, llm.Message{Role: llm.RoleAssistant, Content: "son"})
	if err := e.store.SaveMessages(ctx, "uzun", msgs); err != nil {
		t.Fatal(err)
	}
	h := ask(t, e, daemon.Message{Type: daemon.TypeHistory, SessionID: "uzun"})
	if n := len(h.History); !h.Cut || n < 5 || h.History[n-1] != (engine.Entry{Kind: engine.EntryAnswer, Text: "son"}) {
		t.Errorf("cut = %v, %d entries", h.Cut, n)
	}
	if s := ask(t, e, daemon.Message{Type: daemon.TypeList}).Sessions; len(s) != 1 || len([]rune(s[0].Title)) != 121 {
		t.Errorf("title = %+v", s)
	}
}

// Onay süresi dolan oturum kayıtta "paused" görünür ama daemon'da yaşar ve
// onaylanınca sürer; kaydı altından silinmemeli.
func TestAPausedLiveSessionIsInUse(t *testing.T) {
	e := startDaemon(t, slow)
	c, id := start(t, e)
	until(t, c, daemon.TypeApprovalRequest)
	if err := e.store.SetSessionStatus(context.Background(), id, store.StatusPaused); err != nil {
		t.Fatal(err)
	}
	for _, typ := range []string{daemon.TypeArchive, daemon.TypeDelete} {
		if r := ask(t, e, daemon.Message{Type: typ, SessionID: id}); r.Code != daemon.ErrCodeInUse {
			t.Errorf("%s = %+v", typ, r)
		}
	}
	// Yazışması henüz kaydedilmemiş canlı oturumun başlığı bellekten gelir.
	if _, err := e.store.DB().Exec(`DELETE FROM messages`); err != nil {
		t.Fatal(err)
	}
	if l := ask(t, e, daemon.Message{Type: daemon.TypeList}).Sessions; len(l) != 1 || l[0].Title != "x'i 2 yap" {
		t.Errorf("list = %+v", l)
	}
	approve(t, c, id)
	until(t, c, daemon.TypeResult)
}
