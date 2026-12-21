// Package store, oturumları, araç çağrılarını, onayları, token kullanımını,
// checkpoint'leri ve olayları SQLite'ta (WAL) kalıcı olarak tutar.
//
// Sürücü, CGO_ENABLED=0 ile tek ikili derlemeyi korumak için saf Go
// modernc.org/sqlite'tır. Şema, ikiliye gömülü SQL migration'larıyla kurulur.
package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/syhgorath/agatha/internal/events/types"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Oturum durumları.
const (
	StatusActive    = "active"
	StatusPaused    = "paused"
	StatusCompleted = "completed"
	StatusFailed    = "failed"
	StatusAbandoned = "abandoned"
)

// Store, SQLite veritabanı bağlantısıdır. Eşzamanlı kullanıma uygundur.
type Store struct {
	db *sql.DB
}

// Open, path'teki veritabanını açar (yoksa oluşturur), zorunlu PRAGMA'ları
// her bağlantıya uygular ve bekleyen migration'ları çalıştırır.
func Open(ctx context.Context, path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("store dizini oluşturulamadı: %w", err)
	}
	q := url.Values{}
	for _, p := range []string{"journal_mode(WAL)", "busy_timeout(5000)", "foreign_keys(1)", "synchronous(NORMAL)"} {
		q.Add("_pragma", p)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	// SQLite tek yazıcılıdır; tek bağlantı "database is locked" yarışlarını önler.
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, err
	}
	// Veritabanı dosyası yalnızca sahibine okunabilir olsun (audit içeriği taşır).
	_ = os.Chmod(path, 0o600)
	return s, nil
}

// Close, bağlantıyı kapatır.
func (s *Store) Close() error { return s.db.Close() }

// DB, testler ve tanılama için alttaki bağlantıyı döner.
func (s *Store) DB() *sql.DB { return s.db }

func (s *Store) migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version INTEGER PRIMARY KEY,
		applied_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP NOT NULL)`); err != nil {
		return fmt.Errorf("migrations table: %w", err)
	}
	names, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(names)
	for _, name := range names {
		version, err := strconv.Atoi(strings.SplitN(filepath.Base(name), "_", 2)[0])
		if err != nil {
			return fmt.Errorf("bad migration name %s", name)
		}
		var applied int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version = ?`, version).Scan(&applied); err != nil {
			return err
		}
		if applied > 0 {
			continue
		}
		body, err := migrations.ReadFile(name)
		if err != nil {
			return err
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, string(body)); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %s: %w", name, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version) VALUES (?)`, version); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func ts(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// Session, bir ajan oturumudur.
type Session struct {
	ID, TraceID, ModelProfile, WorkspacePath, ParentID string
	Status                                             string
	CreatedAt                                          time.Time
}

// CreateSession, yeni bir oturum kaydı ekler.
func (s *Store) CreateSession(ctx context.Context, se Session) error {
	if se.CreatedAt.IsZero() {
		se.CreatedAt = time.Now()
	}
	if se.Status == "" {
		se.Status = StatusActive
	}
	var parent any
	if se.ParentID != "" {
		parent = se.ParentID
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO sessions
		(id, trace_id, created_at, updated_at, status, model_profile, workspace_path, parent_session_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		se.ID, se.TraceID, ts(se.CreatedAt), ts(se.CreatedAt), se.Status, se.ModelProfile, se.WorkspacePath, parent)
	return err
}

// SetSessionStatus, oturumun durumunu günceller.
func (s *Store) SetSessionStatus(ctx context.Context, id, status string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE sessions SET status = ?, updated_at = ? WHERE id = ?`, status, ts(time.Now()), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("session %s not found", id)
	}
	return nil
}

// SessionStatus, oturumun durumunu döner.
func (s *Store) SessionStatus(ctx context.Context, id string) (string, error) {
	var st string
	err := s.db.QueryRowContext(ctx, `SELECT status FROM sessions WHERE id = ?`, id).Scan(&st)
	return st, err
}

// ToolCall, çalıştırılmış (ya da reddedilmiş/iptal edilmiş) bir araç çağrısıdır.
// Argümanlar yazılmadan önce redakte edilmiş olmalıdır.
type ToolCall struct {
	ID, SessionID, Tool, ArgsJSON string
	ExitCode                      *int
	Duration                      time.Duration
	Truncated                     bool
	FullLogPath                   string
	ApprovedBy, ApprovalDecision  string
	At                            time.Time
}

// Approval, bir araç çağrısı için verilen onay kararıdır.
type Approval struct {
	ID       string
	Decision string // approved | rejected | expired
	Actor    string // user | session | policy
	Scope    string // once | session | edited
	At       time.Time
}

// RecordToolCall, araç çağrısını ve (varsa) onay kararını tek işlemde yazar.
func (s *Store) RecordToolCall(ctx context.Context, tc ToolCall, ap *Approval) error {
	if tc.At.IsZero() {
		tc.At = time.Now()
	}
	sum := sha256.Sum256([]byte(tc.Tool + "\x00" + tc.ArgsJSON))
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var exit any
	if tc.ExitCode != nil {
		exit = *tc.ExitCode
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO tool_calls
		(id, session_id, tool_name, args_hash, args_json, exit_code, duration_ms, truncated, full_log_path, approved_by, approval_decision, ts)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		tc.ID, tc.SessionID, tc.Tool, hex.EncodeToString(sum[:]), tc.ArgsJSON, exit, tc.Duration.Milliseconds(),
		boolInt(tc.Truncated), nullable(tc.FullLogPath), nullable(tc.ApprovedBy), nullable(tc.ApprovalDecision), ts(tc.At)); err != nil {
		return err
	}
	if ap != nil {
		if ap.At.IsZero() {
			ap.At = tc.At
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO approvals (id, tool_call_id, decision, actor, scope, ts) VALUES (?, ?, ?, ?, ?, ?)`,
			ap.ID, tc.ID, ap.Decision, ap.Actor, ap.Scope, ts(ap.At)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// TokenUsage, tek bir model çağrısının token kullanımıdır.
type TokenUsage struct {
	ID, SessionID, Model, Provider string
	PromptTokens, CompletionTokens int
	At                             time.Time
}

// RecordTokenUsage, token kullanımını yazar.
func (s *Store) RecordTokenUsage(ctx context.Context, u TokenUsage) error {
	if u.At.IsZero() {
		u.At = time.Now()
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO token_usage (id, session_id, model, provider, prompt_tokens, completion_tokens, ts)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, u.ID, u.SessionID, u.Model, u.Provider, u.PromptTokens, u.CompletionTokens, ts(u.At))
	return err
}

// Checkpoint, bir git checkpoint referansının kaydıdır.
type Checkpoint struct {
	ID, SessionID, GitRef, Reason string
	CreatedAt                     time.Time
}

// RecordCheckpoint, checkpoint kaydını yazar.
func (s *Store) RecordCheckpoint(ctx context.Context, c Checkpoint) error {
	if c.CreatedAt.IsZero() {
		c.CreatedAt = time.Now()
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO checkpoints (id, session_id, git_ref, created_at, reason) VALUES (?, ?, ?, ?, ?)`,
		c.ID, c.SessionID, c.GitRef, ts(c.CreatedAt), c.Reason)
	return err
}

// RecordEvent, veri yolu olayını kalıcı olarak yazar (olay kimliğiyle idempotent).
func (s *Store) RecordEvent(ctx context.Context, ev types.Envelope) error {
	payload, err := json.Marshal(ev.Payload)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO events (id, session_id, trace_id, version, ts, kind, payload_json)
		VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT(id) DO NOTHING`,
		ev.ID, ev.SessionID, ev.TraceID, ev.Version, ts(ev.Timestamp), string(ev.Kind), string(payload))
	return err
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}
