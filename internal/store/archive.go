package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/syhgorath/agatha/internal/llm"
)

var (
	// ErrNoSession, böyle bir ana oturum yoksa döner.
	ErrNoSession = errors.New("no such session")
	// ErrSessionActive, çalışan oturum arşivlenmek ya da silinmek istenince döner.
	ErrSessionActive = errors.New("session is still running")
)

// SetArchived, oturumu listeden kaldırır ya da geri getirir; hiçbir kaydı
// silmez ve sürdürme süresini uzatmaz.
func (s *Store) SetArchived(ctx context.Context, id string, archived bool) error {
	var at any
	if archived {
		at = ts(time.Now())
	}
	res, err := s.db.ExecContext(ctx, `UPDATE sessions SET archived_at = ?
		WHERE id = ? AND parent_session_id IS NULL AND (status <> ? OR ? IS NULL)`, at, id, StatusActive, at)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return s.whyUntouched(ctx, id)
	}
	return nil
}

// DeleteSession, oturumu ve alt ajanlarını bütün kayıtlarıyla kalıcı olarak
// siler ve silinen kimlikleri döner. Alt ajanlar geride kalsaydı üst oturumsuz
// kalıp listeye ana oturum gibi girerdi. Proje hafızası ve planlar kalır.
func (s *Store) DeleteSession(ctx context.Context, id string) ([]string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `WITH RECURSIVE family(id) AS (
			SELECT id FROM sessions WHERE id = ? AND parent_session_id IS NULL AND status <> ?
			UNION SELECT s.id FROM sessions s JOIN family f ON s.parent_session_id = f.id)
		SELECT id FROM family`, id, StatusActive)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var one string
		if err := rows.Scan(&one); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, one)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		tx.Rollback() // tek bağlantı var; aşağıdaki sorgu onu bekler
		return nil, s.whyUntouched(ctx, id)
	}
	for _, one := range ids {
		if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, one); err != nil {
			return nil, err
		}
	}
	return ids, tx.Commit()
}

func (s *Store) whyUntouched(ctx context.Context, id string) error {
	if _, err := s.Session(ctx, id); err != nil {
		return err
	}
	return fmt.Errorf("%w: %s", ErrSessionActive, id)
}

// FirstMessage, oturumun ilk kullanıcı mesajını döner; geçmişi kayıtlı
// değilse boş mesaj.
func (s *Store) FirstMessage(ctx context.Context, id string) (m llm.Message, err error) {
	var raw string
	err = s.db.QueryRowContext(ctx, `SELECT message_json FROM messages WHERE session_id = ? AND role = ? ORDER BY seq LIMIT 1`, id, llm.RoleUser).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return m, nil
	}
	if err != nil {
		return m, err
	}
	return m, json.Unmarshal([]byte(raw), &m)
}
