package daemon

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/syhgorath/agatha/internal/events/types"
	"github.com/syhgorath/agatha/internal/security"
	"github.com/syhgorath/agatha/internal/store"
)

// subscriberBuffer, bir istemciye gönderilmeyi bekleyen en fazla mesajdır.
// Dolarsa istemci bağlantısı düşürülür; oturum hiçbir zaman beklemez
// ("slow consumer" politikası, docs/architecture/03 §3).
const subscriberBuffer = 64

// Replay isteyen istemci için tutulan en fazla olay ve çıktı satırı; komut
// çıktısı hızlı aktığı için kuyruğu da daha uzundur.
const (
	maxEvents    = 1000
	maxTerminal  = 3000
	replayBuffer = 4096
)

type subscriber struct {
	ch     chan Message
	replay bool
	closed bool
}

type pendingApproval struct {
	id   string
	reqs []security.ApprovalRequest
	resp chan []security.Response
}

// session, daemon'da çalışan tek bir ajan oturumudur. Aynı zamanda motorun
// Approver'ıdır: onay isteklerini bağlı istemcilere iletir ve zaman aşımı
// kurallarını uygular.
type session struct {
	id, workspace, model string
	prompt               string
	op, record           string // plan ya da konsey işlemi
	args                 []string
	created              time.Time
	cancel               context.CancelFunc
	timing               Timing
	runner               Runner
	statusStore          func(ctx context.Context, status string) // nil olabilir

	mu      sync.Mutex
	subs    map[*subscriber]struct{}
	pending *pendingApproval
	status  string   // active | paused
	final   *Message // oturum bittiyse son mesaj
	events  []Message
	output  []Message // TypeTerminal
	jobs    *Message  // son JobsChanged; uzun oturumda olaylarla birlikte atılmaz
}

// Timing, onay zaman aşımı kurallarıdır (policy.default.yaml: daemon.*).
type Timing struct {
	ApprovalWarn    time.Duration // uyarı (varsayılan 25 dk)
	ApprovalTimeout time.Duration // PAUSED (varsayılan 30 dk)
	AbandonAfter    time.Duration // PAUSED → ABANDONED (varsayılan 24 sa)
}

// DefaultTiming, belgelenen varsayılanlardır.
var DefaultTiming = Timing{ApprovalWarn: 25 * time.Minute, ApprovalTimeout: 30 * time.Minute, AbandonAfter: 24 * time.Hour}

func newSession(id, workspace, model string, cancel context.CancelFunc, t Timing) *session {
	return &session{id: id, workspace: workspace, model: model, created: time.Now(), cancel: cancel,
		timing: t, subs: map[*subscriber]struct{}{}, status: store.StatusActive}
}

// subscribe, istemciyi oturuma bağlar ve kaçırdığı durumu (bekleyen onay,
// duraklatma ya da sonuç) hemen iletir.
func (s *session) subscribe(replay bool) *subscriber {
	s.mu.Lock()
	defer s.mu.Unlock()
	size := subscriberBuffer
	if replay {
		size = replayBuffer + 1 + len(s.events) + len(s.output)
	}
	sub := &subscriber{ch: make(chan Message, size), replay: replay}
	if replay {
		sub.ch <- Message{Type: TypeStarted, SessionID: s.id, Prompt: s.prompt, Workspace: s.workspace, Op: s.op, RecordID: s.record, Args: s.args}
		for _, m := range s.events {
			sub.ch <- m
		}
		for _, m := range s.output {
			sub.ch <- m
		}
		if s.jobs != nil && s.final == nil { // oturum bitince işler de kapanır
			sub.ch <- *s.jobs
		}
	}
	if s.final != nil {
		sub.ch <- *s.final
		close(sub.ch)
		sub.closed = true
		return sub
	}
	s.subs[sub] = struct{}{}
	if s.status != store.StatusActive {
		sub.ch <- Message{Type: TypeStatus, SessionID: s.id, Status: s.status}
	}
	if s.pending != nil {
		sub.ch <- Message{Type: TypeApprovalRequest, SessionID: s.id, ApprovalID: s.pending.id, Requests: s.pending.reqs}
	}
	return sub
}

func (s *session) unsubscribe(sub *subscriber) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.subs[sub]; ok {
		delete(s.subs, sub)
		if !sub.closed {
			close(sub.ch)
			sub.closed = true
		}
	}
}

// broadcast, mesajı bağlı tüm istemcilere iletir; yetişemeyen istemci düşürülür.
func (s *session) broadcast(m Message) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.broadcastLocked(m)
}

func (s *session) broadcastLocked(m Message) {
	m.SessionID = s.id
	switch m.Type {
	case TypeEvent:
		if m.Event != nil && m.Event.Kind == types.KindJobsChanged {
			s.jobs = &m
		} else {
			s.events = appendCapped(s.events, m, maxEvents)
		}
	case TypeTerminal:
		s.output = appendCapped(s.output, m, maxTerminal)
	}
	for sub := range s.subs {
		if m.Type == TypeTerminal && !sub.replay {
			continue
		}
		select {
		case sub.ch <- m:
		default:
			delete(s.subs, sub)
			close(sub.ch)
			sub.closed = true
		}
	}
}

// terminal, komut çıktısının bir satırını iletir.
func (s *session) terminal(source, line string) {
	s.broadcast(Message{Type: TypeTerminal, Source: source, Line: line})
}

// appendCapped, m'yi ekler; sınır aşılınca eskileri toplu atar.
func appendCapped(list []Message, m Message, max int) []Message {
	if list = append(list, m); len(list) > max+max/4 {
		list = append([]Message(nil), list[len(list)-max:]...)
	}
	return list
}

// finish, son mesajı kaydeder, istemcilere iletir ve bağlantıları kapatır.
func (s *session) finish(m Message) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m.SessionID = s.id
	s.final = &m
	s.pending = nil
	s.broadcastLocked(m)
	for sub := range s.subs {
		delete(s.subs, sub)
		close(sub.ch)
		sub.closed = true
	}
}

func (s *session) setStatus(status string) {
	s.mu.Lock()
	changed := s.status != status
	s.status = status
	if changed {
		s.broadcastLocked(Message{Type: TypeStatus, Status: status})
	}
	s.mu.Unlock()
	if changed && s.statusStore != nil {
		s.statusStore(context.Background(), status)
	}
}

func (s *session) summary() SessionSummary {
	s.mu.Lock()
	defer s.mu.Unlock()
	return SessionSummary{ID: s.id, Title: title(s.prompt), Status: s.status, Workspace: s.workspace, Model: s.model,
		CreatedAt: s.created, Live: s.final == nil, Waiting: s.pending != nil}
}

// answer, bekleyen onay isteğine istemcinin yanıtını iletir.
func (s *session) answer(id string, responses []security.Response) error {
	s.mu.Lock()
	p := s.pending
	if p == nil {
		s.mu.Unlock()
		return errors.New("no pending approval (it may have been answered by another client)")
	}
	if id != "" && id != p.id {
		s.mu.Unlock()
		return errors.New("this approval request is no longer pending")
	}
	if len(responses) != len(p.reqs) {
		s.mu.Unlock()
		return fmt.Errorf("expected %d responses, got %d", len(p.reqs), len(responses))
	}
	s.pending = nil
	s.mu.Unlock()
	p.resp <- responses
	return nil
}

// Approve, security.Approver'dır. İsteği bağlı (ve sonradan bağlanacak)
// istemcilere sunar ve yanıtı bekler:
//
//   - ApprovalWarn dolunca istemcilere approval_expiring_soon gönderilir,
//   - ApprovalTimeout dolunca oturum "paused" olur ama beklemeye devam eder;
//     bir istemci bağlanıp yanıt verirse oturum kaldığı yerden sürer,
//   - duraklatmadan sonra AbandonAfter dolarsa security.ErrAbandoned döner.
func (s *session) Approve(ctx context.Context, reqs []security.ApprovalRequest) ([]security.Response, error) {
	p := &pendingApproval{id: newID(), reqs: reqs, resp: make(chan []security.Response, 1)}
	s.mu.Lock()
	s.pending = p
	s.broadcastLocked(Message{Type: TypeApprovalRequest, ApprovalID: p.id, Requests: reqs})
	s.mu.Unlock()

	clear := func() {
		s.mu.Lock()
		if s.pending == p {
			s.pending = nil
		}
		s.mu.Unlock()
	}
	warn := time.NewTimer(s.timing.ApprovalWarn)
	defer warn.Stop()
	pause := time.NewTimer(s.timing.ApprovalTimeout)
	defer pause.Stop()
	var abandon <-chan time.Time

	for {
		select {
		case r := <-p.resp:
			s.setStatus(store.StatusActive)
			return r, nil
		case <-warn.C:
			s.broadcast(Message{Type: TypeExpiringSoon})
		case <-pause.C:
			s.setStatus(store.StatusPaused)
			t := time.NewTimer(s.timing.AbandonAfter)
			defer t.Stop()
			abandon = t.C
		case <-abandon:
			clear()
			return nil, security.ErrAbandoned
		case <-ctx.Done():
			clear()
			return nil, ctx.Err()
		}
	}
}
