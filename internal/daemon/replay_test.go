package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"testing"

	"github.com/syhgorath/agatha/internal/events"
	"github.com/syhgorath/agatha/internal/events/types"
	"github.com/syhgorath/agatha/internal/security"
)

func drain(sub *subscriber) (n int, last Message) {
	for len(sub.ch) > 0 {
		last = <-sub.ch
		n++
	}
	return n, last
}

// Çıktı satırları yalnızca Replay isteyene gider: kuyruğu kısa olan eski
// istemciler (agentd attach) hızlı akan bir komutta düşürülürdü.
func TestTerminalGoesOnlyToReplayClients(t *testing.T) {
	s := newSession("s", "/ws", "m", func() {}, DefaultTiming)
	plain, full := s.subscribe(false), s.subscribe(true)
	for i := range replayBuffer / 2 {
		s.terminal("", fmt.Sprint(i))
	}
	if n, _ := drain(plain); n != 0 || plain.closed {
		t.Errorf("plain client got %d messages, closed=%v", n, plain.closed)
	}
	if n, m := drain(full); n != replayBuffer/2+1 || m.Line != fmt.Sprint(replayBuffer/2-1) || full.closed {
		t.Errorf("replay client got %d messages, last %+v", n, m)
	}
}

// Geçmiş sınırlı tutulur, en yeni satırlar kalır ve bağlanmak hiç beklemez.
func TestHistoryIsBounded(t *testing.T) {
	s := newSession("s", "/ws", "m", func() {}, DefaultTiming)
	for i := range 4 * maxTerminal {
		s.terminal("", fmt.Sprint(i))
		s.broadcast(Message{Type: TypeEvent, Event: &types.Envelope{}})
	}
	if n := len(s.output); n < maxTerminal || n > maxTerminal*5/4 {
		t.Errorf("output lines = %d", n)
	}
	if first := s.output[0].Line; first != fmt.Sprint(4*maxTerminal-len(s.output)) {
		t.Errorf("oldest kept line = %s; the newest lines must be kept, without gaps", first)
	}
	if n := len(s.events); n < maxEvents || n > maxEvents*5/4 {
		t.Errorf("events = %d", n)
	}
	want := 1 + len(s.output) + len(s.events)
	if n, m := drain(s.subscribe(true)); n != want || m.Line != fmt.Sprint(4*maxTerminal-1) {
		t.Errorf("replayed %d of %d, last %+v", n, want, m)
	}
}

func TestRecentSessionsAreBounded(t *testing.T) {
	srv := &Server{}
	for i := range maxRecent + 5 {
		srv.remember(newSession(fmt.Sprint(i), "", "", func() {}, DefaultTiming))
	}
	again := newSession("20", "", "", func() {}, DefaultTiming)
	srv.remember(again)
	if len(srv.recent) != maxRecent || srv.finished("0") != nil || srv.finished("24") == nil {
		t.Errorf("recent = %d", len(srv.recent))
	}
	if srv.finished("20") != again {
		t.Error("a resumed session must replace its older record")
	}
}

// Sürdürülen oturum, yarıda kalan kısmın isteğini ve çıktısını da gösterir.
func TestResumeKeepsTheEarlierView(t *testing.T) {
	release := make(chan struct{})
	close(release)
	srv := &Server{sessions: map[string]*session{}, workspaces: map[string]string{}, cfg: Config{
		Logger: slog.New(slog.DiscardHandler), Timing: DefaultTiming,
		Build: func(context.Context, Message, string, security.Approver, *events.Bus, func(source, line string)) (Runner, string, func(), error) {
			return waitRunner{release}, "/ws", func() {}, nil
		}}}
	old := newSession("s", "/ws", "m", func() {}, DefaultTiming)
	old.prompt = "ilk istek"
	old.terminal("", "eski satır")
	srv.remember(old)
	if _, err := srv.start(context.Background(), Message{Type: TypeResume, SessionID: "s"}); err != nil {
		t.Fatal(err)
	}
	srv.wg.Wait()
	sub := srv.finished("s").subscribe(true)
	if m := <-sub.ch; m.Prompt != "ilk istek" {
		t.Errorf("prompt = %q", m.Prompt)
	}
	if m := <-sub.ch; m.Line != "eski satır" {
		t.Errorf("replayed %+v", m)
	}
}

// Çalışan işler uzun oturumda da sonradan bağlanana gösterilir; oturum bitince
// işler de kapandığı için gösterilmez.
func TestJobsSurviveTheEventLimit(t *testing.T) {
	s := newSession("s", "/ws", "m", func() {}, DefaultTiming)
	for _, n := range []int{1, 2} {
		s.broadcast(Message{Type: TypeEvent, Event: &types.Envelope{Kind: types.KindJobsChanged, Payload: types.JobsChanged{Running: make([]types.Job, n)}}})
	}
	for range 2 * maxEvents {
		s.broadcast(Message{Type: TypeEvent, Event: &types.Envelope{}})
	}
	jobs := func() (out []int) {
		sub := s.subscribe(true)
		for len(sub.ch) > 0 {
			if m := <-sub.ch; m.Event != nil && m.Event.Kind == types.KindJobsChanged {
				out = append(out, len(m.Event.Payload.(types.JobsChanged).Running))
			}
		}
		return out
	}
	if got := jobs(); len(got) != 1 || got[0] != 2 {
		t.Errorf("replayed job lists = %v, want only the last one", got)
	}
	s.finish(Message{Type: TypeResult})
	if got := jobs(); got != nil {
		t.Errorf("finished session still shows jobs: %v", got)
	}
}
