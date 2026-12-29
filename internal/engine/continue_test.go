package engine

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/memory"
	"github.com/syhgorath/agatha/internal/store"
)

// Sohbetin ikinci isteği öncekileri görür, bütçesi baştan başlar ve oturum
// kaydı doğru durumda kalır.
func TestContinueKeepsConversation(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	p := &scriptedProvider{replies: []llm.Message{final("birinci cevap"), final("ikinci cevap")}}
	e := New(p, &fakeTools{}, nil, Config{SessionID: "s1", Workspace: "/w", Store: st, TokenBudget: 5000})
	if _, err := e.Continue(ctx, "birinci istek"); err != nil {
		t.Fatal(err)
	}
	e.spent = 4990
	res, err := e.Continue(ctx, "ikinci istek")
	if err != nil || res.Answer != "ikinci cevap" {
		t.Fatalf("%+v, %v", res, err)
	}
	sent := p.calls[1]
	if n := len(sent); n != 4 || sent[1].Content != "birinci istek" || sent[2].Content != "birinci cevap" || sent[3].Content != memory.FollowUpPrefix+"ikinci istek" {
		t.Fatalf("sent = %+v", sent)
	}
	if s, _ := st.SessionStatus(ctx, "s1"); s != store.StatusCompleted {
		t.Fatal(s)
	}
	p.err = errors.New("sunucu yok")
	if _, err := e.Continue(ctx, "üçüncü"); err == nil {
		t.Fatal("no error")
	}
	// Kesilen sohbet sürdürülünce ilk değil, son istek hatırlatılır.
	ri, err := st.LoadForResume(ctx, "s1", func(int, string) bool { return false })
	if err != nil {
		t.Fatal(err)
	}
	if got := originalRequest(ri.Messages); got != "üçüncü" {
		t.Fatalf("request = %q", got)
	}
	// Yarıda kesilen araç çağrısı sonraki istekte geçersiz geçmiş bırakmaz.
	p.err = nil
	e.messages = append(e.messages, toolCall("c9", "bash_exec", "{}"))
	p.replies = append(p.replies, final(""), final("tamam"), final("tamam"), final("tamam"))
	if _, err := e.Continue(ctx, "dördüncü"); err != nil {
		t.Fatal(err)
	}
	last := p.calls[len(p.calls)-1]
	answered := false
	for _, m := range last {
		answered = answered || m.ToolCallID == "c9" && strings.Contains(m.Content, "INTERRUPTED")
	}
	if !answered {
		t.Fatal("the interrupted call has no result")
	}
}
