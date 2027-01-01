package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/syhgorath/agatha/internal/engine"
	"github.com/syhgorath/agatha/internal/store"
)

const (
	maxTitle = 120 // listede gösterilen istek, karakter
	// maxHistoryBytes, tek mesajda gönderilen geçmiştir; maxMessageBytes'ın altında kalmalı.
	maxHistoryBytes = maxMessageBytes * 3 / 4
)

// title, isteği liste için tek satıra indirir.
func title(prompt string) string {
	r := []rune(strings.Join(strings.Fields(prompt), " "))
	if len(r) > maxTitle {
		return string(r[:maxTitle]) + "…"
	}
	return string(r)
}

// manage, kayıtlı oturumla ilgili tek seferlik isteği yerine getirir.
func (s *Server) manage(ctx context.Context, req Message) Message {
	refuse := func(err error) Message {
		code := ErrCodeBadReq
		switch {
		case errors.Is(err, store.ErrNoSession):
			code = ErrCodeNotFound
		case errors.Is(err, store.ErrSessionActive):
			code = ErrCodeInUse
		}
		return Message{Type: TypeError, Code: code, SessionID: req.SessionID, Error: err.Error()}
	}
	st := s.cfg.Store
	if st == nil {
		return refuse(errors.New("sessions are not stored (--db is empty)"))
	}
	if req.Type == TypeArchive && req.SessionID == "" {
		return s.archiveFinished(ctx, refuse)
	}
	info, err := st.Session(ctx, req.SessionID)
	if err != nil {
		return refuse(err)
	}
	ok := Message{Type: TypeOK, SessionID: req.SessionID}
	switch req.Type {
	case TypeHistory:
		msgs, err := st.LoadMessages(ctx, info.ID)
		if err != nil {
			return refuse(err)
		}
		usage, err := st.Usage(ctx, info.ID)
		if err != nil {
			return refuse(err)
		}
		entries := engine.Transcript(msgs)
		kept := newest(entries, maxHistoryBytes)
		return Message{Type: TypeHistory, SessionID: info.ID, Workspace: info.Workspace, Status: info.Status, History: kept, Cut: len(kept) < len(entries), Usage: usage}
	case TypeDiff:
		m, err := s.diff(ctx, info)
		if err != nil {
			return refuse(err)
		}
		return m
	case TypeUnarchive:
		err = st.SetArchived(ctx, info.ID, false)
	case TypeArchive:
		if err = s.idle(info); err == nil {
			err = st.SetArchived(ctx, info.ID, true)
		}
	case TypeDelete:
		var gone []string
		if err = s.idle(info); err == nil {
			gone, err = st.DeleteSession(ctx, info.ID)
		}
		if err == nil {
			s.forget(info.ID)
			if s.cfg.Deleted != nil {
				s.cfg.Deleted(gone)
			}
			s.cfg.Logger.Info("oturum silindi", "session", info.ID)
		}
	}
	if err != nil {
		return refuse(err)
	}
	return ok
}

// archiveFinished, bitmiş ve bırakılmış bütün oturumları arşivler. Yarıda
// kalan ve duraklatılanlar sürdürülebildiği için listede kalır.
func (s *Server) archiveFinished(ctx context.Context, refuse func(error) Message) Message {
	list, err := s.cfg.Store.ListSessions(ctx, 0)
	if err != nil {
		return refuse(err)
	}
	for _, info := range list {
		if info.Status != store.StatusCompleted && info.Status != store.StatusAbandoned || s.idle(info) != nil {
			continue
		}
		if err := s.cfg.Store.SetArchived(ctx, info.ID, true); err != nil && !errors.Is(err, store.ErrSessionActive) {
			return refuse(err)
		}
	}
	return Message{Type: TypeOK}
}

// idle, oturumu bu daemon ya da başka bir süreç (ör. açık bir agentd tui)
// kullanıyorsa ErrSessionActive döner: kaydı silinen oturum sürdürülemez.
func (s *Server) idle(info store.SessionInfo) error {
	if s.get(info.ID) != nil || info.OwnerPID > 0 && s.cfg.OwnerAlive != nil && s.cfg.OwnerAlive(info.OwnerPID, info.OwnerStarted) {
		return fmt.Errorf("%w: %s", store.ErrSessionActive, info.ID)
	}
	return nil
}

// forget, silinen oturumu bellekteki son oturumlardan da çıkarır.
func (s *Server) forget(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recent = slices.DeleteFunc(s.recent, func(o *session) bool { return o.id == id })
}

// newest, JSON olarak limit bayta sığan en yeni parçaları döner.
func newest(entries []engine.Entry, limit int) []engine.Entry {
	i := len(entries)
	for ; i > 0; i-- {
		b, err := json.Marshal(entries[i-1])
		if limit -= len(b) + 1; err != nil || limit < 0 {
			break
		}
	}
	return entries[i:]
}
