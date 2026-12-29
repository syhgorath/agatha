package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/syhgorath/agatha/internal/security"
)

// frame, ajandan gelen yeniliklerin en sık çizilme aralığıdır.
const frame = 80 * time.Millisecond

// Runner, tek bir kullanıcı isteğini yürütür.
type Runner func(ctx context.Context, prompt string) (answer, warning string, err error)

// Options, kokpitin ayarlarıdır.
type Options struct {
	In, Out *os.File // terminal
	Hub     *Hub
	Run     Runner
	Title   string
	First   string // doluysa açılır açılmaz gönderilen istek
	NoColor bool
}

const (
	enterScreen = "\x1b[?1049h\x1b[?25l\x1b[?7l\x1b[?2004h\x1b[2J" // yedek ekran, imleç gizli, satır taşması kapalı, yapıştırma işaretli
	leaveScreen = "\x1b[?2004l\x1b[?7h\x1b[?25h\x1b[?1049l"
)

// Run, kokpiti kullanıcı çıkana ya da ctx iptal edilene kadar çalıştırır.
// Dönmeden önce terminali eski haline getirir ve süren isteği durdurup bekler.
func Run(ctx context.Context, o Options) error {
	saved, err := term.MakeRaw(int(o.In.Fd()))
	if err != nil {
		return fmt.Errorf("terminal hazırlanamadı: %w", err)
	}
	fmt.Fprint(o.Out, enterScreen)
	restored := false
	restore := func() {
		if !restored {
			restored = true
			fmt.Fprint(o.Out, leaveScreen)
			_ = term.Restore(int(o.In.Fd()), saved)
		}
	}
	defer restore()

	work, stopAll := context.WithCancel(ctx)
	defer stopAll()
	m := newModel(o.Hub, o.Title, !o.NoColor)
	done := make(chan struct{}, 1)
	stop := func() {}
	m.stop = func() { stop() }
	m.submit = func(prompt string) {
		var run context.Context
		run, stop = context.WithCancel(work)
		go func() {
			answer, warning, err := o.Run(run, prompt)
			o.Hub.finish(answer, warning, err)
			done <- struct{}{}
		}()
	}

	input := make(chan []byte)
	go readInput(ctx, o.In, input)
	resize := make(chan os.Signal, 1)
	signal.Notify(resize, syscall.SIGWINCH)
	defer signal.Stop(resize)
	tick := time.NewTicker(frame)
	defer tick.Stop()

	var keys keyParser
	s := screen{w: o.Out}
	size := func() {
		if w, h, err := term.GetSize(int(o.Out.Fd())); err == nil {
			m.width, m.height = w, h
			s.reset()
		}
	}
	size()
	if o.First != "" {
		m.setInput(o.First)
		m.enter(time.Now())
	}
	quit := false
	for !quit {
		now := time.Now()
		m.refresh(now)
		s.draw(m.view(now))
		select {
		case <-ctx.Done():
			quit = true
		case chunk, ok := <-input:
			quit = !ok // terminal kapandı
			for _, k := range keys.feed(chunk) {
				if quit = m.handle(k, time.Now()); quit {
					break
				}
			}
		case <-resize:
			size()
		case <-done:
			m.running, m.stopping, m.notice = false, false, ""
			stop()
		case <-tick.C:
		}
	}
	stopAll()
	restore()
	if m.running {
		fmt.Fprintln(o.Out, "Süren istek durduruluyor…")
		<-done
	}
	return nil
}

func readInput(ctx context.Context, r io.Reader, out chan<- []byte) {
	defer close(out)
	for {
		buf := make([]byte, 4096)
		n, err := r.Read(buf)
		if n > 0 {
			select {
			case out <- buf[:n]:
			case <-ctx.Done():
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// finish, biten isteğin sonucunu sohbete yazar.
func (h *Hub) finish(answer, warning string, err error) {
	switch {
	case errors.Is(err, security.ErrApprovalTimeout):
		h.Note("Yazarak sürdürebilirsin.")
	case errors.Is(err, context.Canceled):
		h.Note("Durduruldu. Yazarak sürdürebilirsin.")
	case err != nil:
		h.Warn("İstek başarısız: " + err.Error())
	default:
		h.add(entryAnswer, answer)
		if warning != "" {
			h.Warn("DOĞRULANMADI: " + warning)
		}
	}
}

// screen, yalnızca değişen satırları yazar.
type screen struct {
	w    io.Writer
	last []string
}

func (s *screen) reset() { s.last = nil }

func (s *screen) draw(lines []string) {
	var b strings.Builder
	if s.last == nil {
		b.WriteString("\x1b[2J")
	}
	for i, l := range lines {
		if i >= len(s.last) || s.last[i] != l {
			fmt.Fprintf(&b, "\x1b[%d;1H\x1b[2K%s", i+1, l)
		}
	}
	if b.Len() > 0 {
		_, _ = io.WriteString(s.w, b.String())
	}
	s.last = lines
}
