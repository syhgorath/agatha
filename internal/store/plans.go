package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/syhgorath/agatha/internal/planner"
)

// ErrPlanChanged, plan okunduktan sonra başka bir süreç onu değiştirdiyse döner.
var ErrPlanChanged = errors.New("plan bu sırada başka bir süreç tarafından değiştirildi")

// PlanRecord, kayıtlı bir plandır.
type PlanRecord struct {
	ID           string
	Workspace    string
	Plan         *planner.Plan
	OwnerPID     int // planı çalıştıran süreç; 0: çalışmıyor
	OwnerStarted string
	CreatedAt    time.Time

	version int
}

// CreatePlan, planı kaydeder ve kimliğini verir.
func (s *Store) CreatePlan(ctx context.Context, workspace string, p *planner.Plan) (*PlanRecord, error) {
	return createPlan(ctx, s.db, workspace, p)
}

// execer, bir veritabanı ya da işlemdir (transaction).
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func createPlan(ctx context.Context, db execer, workspace string, p *planner.Plan) (*PlanRecord, error) {
	body, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	r := &PlanRecord{ID: shortID(), Workspace: workspace, Plan: p, CreatedAt: time.Now(), version: 1}
	_, err = db.ExecContext(ctx, `INSERT INTO plans (id, workspace_path, version, body_json, created_at, updated_at) VALUES (?, ?, 1, ?, ?, ?)`,
		r.ID, workspace, string(body), ts(r.CreatedAt), ts(r.CreatedAt))
	return r, err
}

// SavePlan, planı ve sahibini yazar. Plan okunduğundan beri değiştiyse
// hiçbir şey yazmaz ve ErrPlanChanged döner.
func (s *Store) SavePlan(ctx context.Context, r *PlanRecord) error {
	body, err := json.Marshal(r.Plan)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE plans SET version = version + 1, body_json = ?, owner_pid = ?, owner_started = ?, updated_at = ?
		WHERE id = ? AND version = ?`, string(body), r.OwnerPID, r.OwnerStarted, ts(time.Now()), r.ID, r.version)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrPlanChanged
	}
	r.version++
	return nil
}

const planColumns = `SELECT id, workspace_path, version, body_json, owner_pid, owner_started, created_at FROM plans WHERE workspace_path = ?`

// LoadPlan, workspace'in planını döner; id boşsa en yenisini.
func (s *Store) LoadPlan(ctx context.Context, workspace, id string) (*PlanRecord, error) {
	r, err := scanPlan(s.db.QueryRowContext(ctx, planColumns+` AND (? = '' OR id = ?) ORDER BY created_at DESC, rowid DESC LIMIT 1`, workspace, id, id))
	if errors.Is(err, sql.ErrNoRows) {
		if id == "" {
			return nil, errors.New("bu workspace'te plan yok")
		}
		return nil, fmt.Errorf("bu workspace'te %s planı yok", id)
	}
	return r, err
}

// ListPlans, workspace'in planlarını yeniden eskiye döner.
func (s *Store) ListPlans(ctx context.Context, workspace string) ([]*PlanRecord, error) {
	rows, err := s.db.QueryContext(ctx, planColumns+` ORDER BY created_at DESC, rowid DESC`, workspace)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*PlanRecord
	for rows.Next() {
		r, err := scanPlan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func scanPlan(row interface{ Scan(...any) error }) (*PlanRecord, error) {
	r := &PlanRecord{Plan: &planner.Plan{}}
	var body, created string
	if err := row.Scan(&r.ID, &r.Workspace, &r.version, &body, &r.OwnerPID, &r.OwnerStarted, &created); err != nil {
		return nil, err
	}
	r.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
	return r, json.Unmarshal([]byte(body), r.Plan)
}
