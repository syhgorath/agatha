package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/syhgorath/agatha/internal/council"
	"github.com/syhgorath/agatha/internal/planner"
)

// ErrCouncilChanged, konsey okunduktan sonra başka bir süreç onu değiştirdiyse döner.
var ErrCouncilChanged = errors.New("konsey bu sırada başka bir süreç tarafından değiştirildi; hiçbir şey yazılmadı")

// CouncilRecord, kayıtlı bir konsey oturumudur.
type CouncilRecord struct {
	ID        string
	Workspace string
	Session   *council.Session
	CreatedAt time.Time

	version int
}

// CreateCouncil, konseyi kaydeder ve kimliğini verir.
func (s *Store) CreateCouncil(ctx context.Context, workspace string, c *council.Session) (*CouncilRecord, error) {
	body, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}
	r := &CouncilRecord{ID: shortID(), Workspace: workspace, Session: c, CreatedAt: time.Now(), version: 1}
	_, err = s.db.ExecContext(ctx, `INSERT INTO councils (id, workspace_path, version, body_json, created_at, updated_at) VALUES (?, ?, 1, ?, ?, ?)`,
		r.ID, workspace, string(body), ts(r.CreatedAt), ts(r.CreatedAt))
	return r, err
}

// SaveCouncil, konseyi yazar. Okunduğundan beri değiştiyse hiçbir şey yazmaz.
func (s *Store) SaveCouncil(ctx context.Context, r *CouncilRecord) error {
	return s.saveCouncil(ctx, s.db, r)
}

func (s *Store) saveCouncil(ctx context.Context, db execer, r *CouncilRecord) error {
	body, err := json.Marshal(r.Session)
	if err != nil {
		return err
	}
	res, err := db.ExecContext(ctx, `UPDATE councils SET version = version + 1, body_json = ?, updated_at = ? WHERE id = ? AND version = ?`,
		string(body), ts(time.Now()), r.ID, r.version)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrCouncilChanged
	}
	r.version++
	return nil
}

// LockCouncil, konseyden yazılan planı kaydeder ve konseyi ona kilitler:
// ya ikisi birden olur ya hiçbiri.
func (s *Store) LockCouncil(ctx context.Context, r *CouncilRecord, p *planner.Plan) (*PlanRecord, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rec, err := createPlan(ctx, tx, r.Workspace, p)
	if err != nil {
		return nil, err
	}
	r.Session.PlanID = rec.ID
	if err = s.saveCouncil(ctx, tx, r); err == nil {
		err = tx.Commit()
	}
	if err != nil {
		r.Session.PlanID = ""
		return nil, err
	}
	return rec, nil
}

// ListCouncils, workspace'in konseylerini yeniden eskiye döner.
func (s *Store) ListCouncils(ctx context.Context, workspace string) ([]*CouncilRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, workspace_path, version, body_json, created_at FROM councils
		WHERE workspace_path = ? ORDER BY created_at DESC, rowid DESC`, workspace)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*CouncilRecord
	for rows.Next() {
		r := &CouncilRecord{Session: &council.Session{}}
		var body, created string
		if err := rows.Scan(&r.ID, &r.Workspace, &r.version, &body, &created); err != nil {
			return nil, err
		}
		r.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
		if err := json.Unmarshal([]byte(body), r.Session); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// LoadCouncil, workspace'in konseyini döner; id boşsa en yenisini.
func (s *Store) LoadCouncil(ctx context.Context, workspace, id string) (*CouncilRecord, error) {
	list, err := s.ListCouncils(ctx, workspace)
	if err != nil {
		return nil, err
	}
	for _, r := range list {
		if id == "" || r.ID == id {
			return r, nil
		}
	}
	if id == "" {
		return nil, errors.New(`bu workspace'te konsey yok; başlatmak için: agentd council new "<konu>"`)
	}
	return nil, fmt.Errorf("bu workspace'te %s konseyi yok", id)
}
