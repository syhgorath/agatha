package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/syhgorath/agatha/internal/events"
	"github.com/syhgorath/agatha/internal/events/types"
	"github.com/syhgorath/agatha/internal/security"
)

// Ekranda tutulan en fazla satır; eskiler atılır.
const (
	maxEntries  = 1000
	maxTermRows = 5000
)

type entryKind int

const (
	entryUser entryKind = iota
	entryAnswer
	entryTool
	entryNote
	entryWarn
)

type entry struct {
	kind entryKind
	text string
}

// approval, kullanıcının yanıtını bekleyen karttır.
type approval struct {
	reqs     []security.ApprovalRequest
	warnAt   time.Time
	deadline time.Time
	reply    chan []security.Response // 1 yer ayrılmıştır
}

// Hub, ajandan ekrana giden her şeyin toplandığı yerdir. Yazanlar hiçbir
// zaman ekranı beklemez; ekran içeriği kendi hızında okur, böylece yavaş bir
// terminal ajanı durdurmaz.
type Hub struct {
	ApprovalWarn, ApprovalTimeout time.Duration

	mu      sync.Mutex
	version int
	entries []entry
	term    []string
	state   types.State
	step    int
	pending *approval
}

// NewHub, verilen onay süreleriyle bir Hub döner.
func NewHub(warn, timeout time.Duration) *Hub {
	return &Hub{ApprovalWarn: warn, ApprovalTimeout: timeout, state: types.StateIdle}
}

func (h *Hub) add(kind entryKind, text string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.version++
	h.entries = append(h.entries, entry{kind, text})
	if n := len(h.entries) - maxEntries; n > 0 {
		h.entries = append([]entry(nil), h.entries[n:]...)
	}
}

// Note, sohbet paneline bir bilgi satırı ekler.
func (h *Hub) Note(text string) { h.add(entryNote, text) }

// Warn, sohbet paneline bir uyarı ekler.
func (h *Hub) Warn(text string) { h.add(entryWarn, text) }

// Terminal, sağ panele redakte edilmiş bir çıktı satırı ekler.
func (h *Hub) Terminal(source, line string) {
	if i := strings.LastIndexByte(strings.TrimRight(line, "\r"), '\r'); i >= 0 {
		line = line[i+1:] // ilerleme çubuğu: satırın son hali
	}
	line = strings.TrimRight(line, "\r")
	if source != "" {
		line = source + " │ " + line
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.version++
	h.term = append(h.term, line)
	if len(h.term) > maxTermRows+500 { // her satırda kopyalamamak için toplu
		h.term = append([]string(nil), h.term[len(h.term)-maxTermRows:]...)
	}
}

// Approve, isteği ekranda gösterir ve yanıtı bekler (security.Approver).
// Süre dolarsa security.ErrApprovalTimeout döner; oturum duraklatılır.
func (h *Hub) Approve(ctx context.Context, reqs []security.ApprovalRequest) ([]security.Response, error) {
	now := time.Now()
	a := &approval{reqs: reqs, warnAt: now.Add(h.ApprovalWarn), deadline: now.Add(h.ApprovalTimeout), reply: make(chan []security.Response, 1)}
	h.setPending(a)
	defer h.setPending(nil)
	expire := time.NewTimer(h.ApprovalTimeout)
	defer expire.Stop()
	select {
	case resp := <-a.reply:
		return resp, nil
	case <-expire.C:
		h.Warn("Onay süresi doldu; oturum duraklatıldı.")
		return nil, security.ErrApprovalTimeout
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (h *Hub) setPending(a *approval) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.version++
	h.pending = a
}

// Subscribe, oturumun olaylarını ekrana bağlar.
func (h *Hub) Subscribe(bus *events.Bus) {
	bus.Subscribe(types.KindStateChanged, func(_ context.Context, ev types.Envelope) error {
		if ev.TraceID != ev.SessionID {
			return nil // alt ajanın durumu ana oturumun durumunu değiştirmez
		}
		p := ev.Payload.(types.StateChanged)
		h.mu.Lock()
		defer h.mu.Unlock()
		h.version++
		h.state, h.step = p.To, p.Step
		return nil
	})
	bus.Subscribe(types.KindToolCallRequested, func(_ context.Context, ev types.Envelope) error {
		p := ev.Payload.(types.ToolCallRequested)
		who := ""
		if ev.TraceID != ev.SessionID {
			who = "alt ajan " + ev.SessionID[:min(6, len(ev.SessionID))] + ": "
		}
		h.add(entryTool, who+toolLine(p.Tool, p.Arguments))
		return nil
	})
	bus.Subscribe(types.KindContextCompacted, func(_ context.Context, ev types.Envelope) error {
		p := ev.Payload.(types.ContextCompacted)
		h.Note(fmt.Sprintf("bağlam sıkıştırıldı (%d → %d token)", p.BeforeTokens, p.AfterTokens))
		return nil
	})
}

// toolLine, araç çağrısını tek satırda özetler.
func toolLine(tool, args string) string {
	var a map[string]any
	if json.Unmarshal([]byte(args), &a) == nil {
		for _, name := range []string{"command", "path", "task", "note"} {
			if v, ok := a[name].(string); ok && v != "" {
				args = v
				break
			}
		}
	}
	args = strings.Join(strings.Fields(args), " ")
	if r := []rune(args); len(r) > 200 {
		args = string(r[:200]) + " …"
	}
	return strings.TrimSpace(tool + " " + args)
}

// Logger, uyarı ve hataları sohbet paneline yazan bir logger döner.
func (h *Hub) Logger() *slog.Logger { return slog.New(&logHandler{hub: h}) }

type logHandler struct {
	hub   *Hub
	attrs []slog.Attr
}

func (l *logHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= slog.LevelWarn
}

func (l *logHandler) Handle(_ context.Context, r slog.Record) error {
	text := r.Message
	add := func(a slog.Attr) bool {
		text += fmt.Sprintf(" · %s: %v", a.Key, a.Value)
		return true
	}
	for _, a := range l.attrs {
		add(a)
	}
	r.Attrs(add)
	l.hub.Warn(text)
	return nil
}

func (l *logHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &logHandler{hub: l.hub, attrs: append(append([]slog.Attr(nil), l.attrs...), attrs...)}
}

func (l *logHandler) WithGroup(string) slog.Handler { return l }
