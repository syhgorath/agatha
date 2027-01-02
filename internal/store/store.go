// Package store, oturumları, araç çağrılarını, onayları, token kullanımını,
// checkpoint'leri ve olayları SQLite'ta (WAL) kalıcı olarak tutar.
//
// Sürücü, CGO_ENABLED=0 ile tek ikili derlemeyi korumak için saf Go
// modernc.org/sqlite'tır. Şema, ikiliye gömülü SQL migration'larıyla kurulur.
package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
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
	"github.com/syhgorath/agatha/internal/llm"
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
	// Veritabanı dosyası yalnızca sahibine okunabilir olsun (audit içeriği ve
	// Faz 3b'den beri konuşma geçmişi taşır). WAL ve paylaşımlı bellek dosyaları
	// da aynı veriyi içerir; umask'la herkese okunur oluşabilirler.
	for _, f := range []string{path, path + "-wal", path + "-shm"} {
		if _, err := os.Stat(f); err == nil {
			_ = os.Chmod(f, 0o600)
		}
	}
	return s, nil
}

// Check, veritabanını değiştirmeden denetler: açılıyor mu, bozuk mu, bu
// sürümün tanımadığı daha yeni bir şeması var mı. Dosya yoksa os.ErrNotExist döner.
func Check(ctx context.Context, path string) error {
	if _, err := os.Stat(path); err != nil {
		return err
	}
	// WAL kipinde salt okunur bağlantı bile yanına -wal ve -shm dosyaları açar.
	// -wal yoksa veritabanını kullanan süreç de yoktur; immutable ile hiçbir
	// dosya oluşmaz.
	mode := "mode=ro"
	if _, err := os.Stat(path + "-wal"); errors.Is(err, fs.ErrNotExist) {
		mode += "&immutable=1"
	}
	db, err := sql.Open("sqlite", "file:"+path+"?"+mode+"&_pragma=busy_timeout(5000)")
	if err != nil {
		return err
	}
	defer db.Close()
	var result string
	if err := db.QueryRowContext(ctx, `PRAGMA quick_check(1)`).Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return fmt.Errorf("database is corrupt: %s", result)
	}
	var version int
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&version); err != nil {
		return err
	}
	names, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return err
	}
	if version > len(names) {
		return fmt.Errorf("database schema %d is newer than this agentd knows (%d)", version, len(names))
	}
	return nil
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

// ts, zamanı hep aynı uzunlukta yazar: kayıtlar metin olarak sıralanır ve
// RFC3339Nano sondaki sıfırları attığı için ".2072Z", ".20721Z"den sonra gelirdi.
func ts(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000000Z") }

// Session, bir ajan oturumudur.
type Session struct {
	ID, TraceID, ModelProfile, WorkspacePath, ParentID string
	Status                                             string
	CreatedAt                                          time.Time
	// Oturumu çalıştıran süreç (çökme kurtarma için).
	OwnerPID     int
	OwnerStarted string
	ReadOnly     bool // sürdürmede aynı araç setiyle kurmak için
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
	var pid, started any
	if se.OwnerPID > 0 {
		pid, started = se.OwnerPID, se.OwnerStarted
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO sessions
		(id, trace_id, created_at, updated_at, status, model_profile, workspace_path, parent_session_id, owner_pid, owner_started, read_only)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		se.ID, se.TraceID, ts(se.CreatedAt), ts(se.CreatedAt), se.Status, se.ModelProfile, se.WorkspacePath, parent, pid, started, boolInt(se.ReadOnly))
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

// SetSessionGoal, oturumun kalıcı hedefini yazar; "" kaldırır.
func (s *Store) SetSessionGoal(ctx context.Context, id, goal string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sessions SET goal = ? WHERE id = ?`, goal, id)
	return err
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

// ModelUsage, bir modelin harcadığı toplam tokendır (istek + cevap).
type ModelUsage struct {
	Model  string `json:"model"`
	Tokens int    `json:"tokens"`
}

// Usage, oturumun ve alt ajanlarının harcamasını model başına, çok harcayan
// önce olacak biçimde döner.
func (s *Store) Usage(ctx context.Context, id string) ([]ModelUsage, error) {
	rows, err := s.db.QueryContext(ctx, `WITH RECURSIVE family(id) AS (
			SELECT ? UNION SELECT s.id FROM sessions s JOIN family f ON s.parent_session_id = f.id)
		SELECT model, SUM(prompt_tokens + completion_tokens) AS total FROM token_usage
		WHERE session_id IN (SELECT id FROM family) GROUP BY model ORDER BY total DESC, model`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ModelUsage
	for rows.Next() {
		var u ModelUsage
		if err := rows.Scan(&u.Model, &u.Tokens); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// Checkpoint, bir git checkpoint referansının kaydıdır.
type Checkpoint struct {
	ID, SessionID, GitRef, Reason string
	CreatedAt                     time.Time
}

// CheckpointEnd, oturum bitince alınan checkpoint'in nedenidir.
const CheckpointEnd = "session end"

// SessionCheckpoints, oturumun checkpoint'lerini eskiden yeniye döner.
func (s *Store) SessionCheckpoints(ctx context.Context, sessionID string) ([]Checkpoint, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, session_id, git_ref, created_at, reason FROM checkpoints
		WHERE session_id = ? ORDER BY created_at, rowid`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Checkpoint
	for rows.Next() {
		var c Checkpoint
		if err := rows.Scan(&c.ID, &c.SessionID, &c.GitRef, &c.CreatedAt, &c.Reason); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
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

// SessionInfo, listeleme için oturum özetidir.
type SessionInfo struct {
	ID, Status, Workspace, Model string
	CreatedAt, UpdatedAt         time.Time
	OwnerPID                     int
	OwnerStarted                 string
}

// ListSessions, arşivlenmemiş oturumları en yeniden eskiye döner (limit <= 0:
// hepsi). Alt ajan oturumları listelenmez: kullanıcı onlara bağlanamaz.
func (s *Store) ListSessions(ctx context.Context, limit int) ([]SessionInfo, error) {
	return s.listSessions(ctx, limit, "archived_at IS NULL AND parent_session_id IS NULL")
}

// ListArchived, arşivlenmiş oturumları en yeniden eskiye döner.
func (s *Store) ListArchived(ctx context.Context, limit int) ([]SessionInfo, error) {
	return s.listSessions(ctx, limit, "archived_at IS NOT NULL AND parent_session_id IS NULL")
}

// Workspaces, ana oturumların çalıştığı klasörleri en son kullanılandan
// eskiye döner; arşivdekiler dahildir.
func (s *Store) Workspaces(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT workspace_path FROM sessions WHERE parent_session_id IS NULL
		GROUP BY workspace_path ORDER BY MAX(created_at) DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Session, tek bir ana oturumun özetini döner; yoksa ErrNoSession.
func (s *Store) Session(ctx context.Context, id string) (SessionInfo, error) {
	list, err := s.listSessions(ctx, 1, "parent_session_id IS NULL AND id = ?", id)
	if err == nil && len(list) == 0 {
		err = fmt.Errorf("%w: %s", ErrNoSession, id)
	}
	if err != nil {
		return SessionInfo{}, err
	}
	return list[0], nil
}

func (s *Store) listSessions(ctx context.Context, limit int, where string, args ...any) ([]SessionInfo, error) {
	q := `SELECT id, status, workspace_path, model_profile, created_at, updated_at,
		COALESCE(owner_pid, 0), COALESCE(owner_started, '')
		FROM sessions WHERE ` + where + " ORDER BY created_at DESC"
	if limit > 0 {
		q += " LIMIT " + strconv.Itoa(limit)
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SessionInfo
	for rows.Next() {
		var si SessionInfo
		var created, updated string
		if err := rows.Scan(&si.ID, &si.Status, &si.Workspace, &si.Model, &created, &updated, &si.OwnerPID, &si.OwnerStarted); err != nil {
			return nil, err
		}
		si.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
		si.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updated)
		out = append(out, si)
	}
	return out, rows.Err()
}

// RecoveryReport, Recover'ın yaptıklarıdır.
type RecoveryReport struct {
	Failed    []string // sahibi ölmüş, geçmişi kayıtlı olmayan çalışan oturumlar
	Abandoned []string // sahibi ölmüş, süresi geçmiş ya da geçmişsiz duraklatılmış oturumlar
	Resumable []string // sahibi ölmüş, geçmişi kayıtlı: "agentd --resume" ile sürdürülebilir
	Skipped   []string // sahibi hâlâ çalışan oturumlar (dokunulmadı)
}

// ResumeWindow, duraklatılmış bir oturumun sürdürülebileceği süredir; sonra
// abandoned sayılır (docs/architecture/03 §3, daemon'daki 24 saat kuralı).
const ResumeWindow = 24 * time.Hour

// Recover, sahibi artık çalışmayan yarım oturumları düzenler
// (docs/architecture/03 §3 "Daemon Restart & Crash Recovery"):
//
//   - Sahibi hâlâ çalışıyorsa (PID + başlangıç zamanı aynı) oturuma dokunulmaz.
//   - Konuşma geçmişi kayıtlıysa (Faz 3b) oturum sürdürülebilir: sahibi ölmüş
//     "active" oturum "paused" olur, "paused" oturum öyle kalır; ResumeWindow
//     içinde sürdürülmezse "abandoned" olur.
//   - Geçmişi kayıtlı değilse (Faz 3b öncesi) sürdürülemez: "active" → "failed",
//     "paused" → "abandoned".
//
// alive, (pid, başlangıç zamanı) çiftinin hâlâ yaşayan aynı süreç olup
// olmadığını söyler.
func (s *Store) Recover(ctx context.Context, alive func(pid int, started string) bool) (RecoveryReport, error) {
	var rep RecoveryReport
	list, err := s.listSessions(ctx, 0, "archived_at IS NULL")
	if err != nil {
		return rep, err
	}
	for _, si := range list {
		if si.Status != StatusActive && si.Status != StatusPaused {
			continue
		}
		if si.OwnerPID > 0 && alive(si.OwnerPID, si.OwnerStarted) {
			rep.Skipped = append(rep.Skipped, si.ID)
			continue
		}
		has, err := s.hasMessages(ctx, si.ID)
		if err != nil {
			return rep, err
		}
		var next string
		switch {
		case has && time.Since(si.UpdatedAt) <= ResumeWindow:
			next = StatusPaused
			rep.Resumable = append(rep.Resumable, si.ID)
		case si.Status == StatusPaused || has:
			next = StatusAbandoned
			rep.Abandoned = append(rep.Abandoned, si.ID)
		default:
			next = StatusFailed
			rep.Failed = append(rep.Failed, si.ID)
		}
		if next == si.Status {
			continue // updated_at'i yenileyip sürdürme süresini uzatma
		}
		if err := s.SetSessionStatus(ctx, si.ID, next); err != nil {
			return rep, err
		}
	}
	return rep, nil
}

func (s *Store) hasMessages(ctx context.Context, id string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages WHERE session_id = ?`, id).Scan(&n)
	return n > 0, err
}

// SaveMessages, oturumun konuşma geçmişini tek işlemde yerine yazar
// (sıkıştırma geçmişi kısalttığı için ekleme değil, değiştirme). İçerik
// çağıran tarafından redakte edilmiş olmalıdır.
func (s *Store) SaveMessages(ctx context.Context, sessionID string, msgs []llm.Message) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM messages WHERE session_id = ?`, sessionID); err != nil {
		return err
	}
	for i, m := range msgs {
		b, err := json.Marshal(m)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO messages (session_id, seq, role, message_json) VALUES (?, ?, ?, ?)`,
			sessionID, i, m.Role, string(b)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// LoadMessages, oturumun kayıtlı konuşma geçmişini sırasıyla döner.
func (s *Store) LoadMessages(ctx context.Context, sessionID string) ([]llm.Message, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT message_json FROM messages WHERE session_id = ? ORDER BY seq`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []llm.Message
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var m llm.Message
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			return nil, fmt.Errorf("stored message: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ErrNotResumable, oturum sürdürülemiyorsa döner; neden mesajdadır.
var ErrNotResumable = errors.New("session cannot be resumed")

// ResumeInfo, sürdürülecek bir oturumun bilgileridir.
type ResumeInfo struct {
	SessionInfo
	ReadOnly bool
	Goal     string // kalıcı hedef komutu; "" yok
	Messages []llm.Message
}

// LoadForResume, oturumun sürdürülebilir olduğunu doğrular ve geçmişini
// döner; durumunu değiştirmez (sahiplenme ClaimSession'dadır). Sürdürülebilir
// oturum: "paused" ya da "failed", sahibi çalışmıyor, geçmişi kayıtlı.
func (s *Store) LoadForResume(ctx context.Context, id string, alive func(pid int, started string) bool) (ResumeInfo, error) {
	var ri ResumeInfo
	var created, updated string
	var ro int
	err := s.db.QueryRowContext(ctx, `SELECT id, status, workspace_path, model_profile, created_at, updated_at,
		COALESCE(owner_pid, 0), COALESCE(owner_started, ''), read_only, goal FROM sessions WHERE id = ?`, id).Scan(
		&ri.ID, &ri.Status, &ri.Workspace, &ri.Model, &created, &updated, &ri.OwnerPID, &ri.OwnerStarted, &ro, &ri.Goal)
	if errors.Is(err, sql.ErrNoRows) {
		return ri, fmt.Errorf("%w: no session %s", ErrNotResumable, id)
	}
	if err != nil {
		return ri, err
	}
	ri.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
	ri.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updated)
	ri.ReadOnly = ro != 0
	switch {
	case ri.Status != StatusPaused && ri.Status != StatusFailed:
		return ri, fmt.Errorf("%w: status is %s (only paused or failed sessions can be resumed)", ErrNotResumable, ri.Status)
	case ri.OwnerPID > 0 && alive(ri.OwnerPID, ri.OwnerStarted):
		return ri, fmt.Errorf("%w: still owned by running process %d", ErrNotResumable, ri.OwnerPID)
	}
	if ri.Messages, err = s.LoadMessages(ctx, id); err != nil {
		return ri, err
	}
	if len(ri.Messages) == 0 {
		return ri, fmt.Errorf("%w: no stored conversation (session predates persistent history)", ErrNotResumable)
	}
	return ri, nil
}

// ClaimSession, oturumu bu süreç adına atomik olarak sahiplenir ve "active"
// yapar; arşivdeyse çıkarır, çalışan oturum listede görünmelidir. Yalnızca "paused" ya da "failed" oturum sahiplenilebilir; aynı
// oturumu iki süreç aynı anda sürdüremez.
func (s *Store) ClaimSession(ctx context.Context, id string, pid int, started string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE sessions SET status = ?, owner_pid = ?, owner_started = ?, updated_at = ?, archived_at = NULL
		WHERE id = ? AND status IN (?, ?)`, StatusActive, pid, started, ts(time.Now()), id, StatusPaused, StatusFailed)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: %s is no longer paused or failed (resumed elsewhere?)", ErrNotResumable, id)
	}
	return nil
}

// MemoryNote, oturumlar arası proje hafızasındaki bir nottur.
type MemoryNote struct {
	ID, Workspace, Note, SessionID string
	CreatedAt                      time.Time
}

// AddMemory, workspace'e bir not ekler ve kimliğini döner. Not çağıran
// tarafından redakte edilmiş olmalıdır.
func (s *Store) AddMemory(ctx context.Context, workspace, note, sessionID string) (string, error) {
	id := shortID()
	_, err := s.db.ExecContext(ctx, `INSERT INTO project_memory (id, workspace_path, note, session_id, created_at) VALUES (?, ?, ?, ?, ?)`,
		id, workspace, note, nullable(sessionID), ts(time.Now()))
	return id, err
}

// ListMemory, workspace'in en yeni limit notunu eskiden yeniye döner (limit <= 0: hepsi).
func (s *Store) ListMemory(ctx context.Context, workspace string, limit int) ([]MemoryNote, error) {
	q := `SELECT id, workspace_path, note, COALESCE(session_id, ''), created_at FROM project_memory
		WHERE workspace_path = ? ORDER BY created_at DESC, rowid DESC`
	if limit > 0 {
		q += " LIMIT " + strconv.Itoa(limit)
	}
	rows, err := s.db.QueryContext(ctx, q, workspace)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MemoryNote
	for rows.Next() {
		var n MemoryNote
		var created string
		if err := rows.Scan(&n.ID, &n.Workspace, &n.Note, &n.SessionID, &created); err != nil {
			return nil, err
		}
		n.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
		out = append([]MemoryNote{n}, out...)
	}
	return out, rows.Err()
}

// DeleteMemory, workspace'teki bir notu siler; başka workspace'in notuna dokunmaz.
func (s *Store) DeleteMemory(ctx context.Context, workspace, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM project_memory WHERE workspace_path = ? AND id = ?`, workspace, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("no note %s in this workspace", id)
	}
	return nil
}

// ClearMemory, workspace'in tüm notlarını siler ve sayısını döner.
func (s *Store) ClearMemory(ctx context.Context, workspace string) (int, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM project_memory WHERE workspace_path = ?`, workspace)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// shortID, kullanıcının elle yazabileceği kısa bir kimlik üretir.
func shortID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
