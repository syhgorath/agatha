// Package audit, araç çağrılarını, onay kararlarını ve model kullanımını
// yapılandırılmış JSON satırları (JSONL) olarak kaydeder.
//
// Faz 2a'da kayıtlar yalnızca dosyaya yazılır; Faz 2c'de SQLite audit
// tablosu birincil kayıt olur ve bu dosya yedek (fallback) olarak kalır.
package audit

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Olay türleri.
const (
	EventSessionStart = "session_start"
	EventSessionEnd   = "session_end"
	EventLLMCall      = "llm_call"
	EventToolCall     = "tool_call"
	EventApproval     = "approval"
	EventCheckpoint   = "checkpoint"
	EventRollback     = "rollback"
	EventCompaction   = "context_compacted"
	// EventContextWindow, sunucunun bağlam penceresi varsayılandan küçük çıktığında yazılır.
	EventContextWindow = "context_window"
	EventStepLimit     = "step_limit" // adım sınırı uzatıldı
	// EventTokenDrift, sağlayıcının token sayısı ile yerel tahmin %5'ten fazla ayrıştığında yazılır.
	EventTokenDrift = "token_usage_drift"
	// EventLLMRetry, geçici bir sağlayıcı hatasından sonra yeniden denemeden önce yazılır.
	EventLLMRetry = "llm_retry"
	// EventDBWriteFailed, SQLite kaydı başarısız olduğunda yerel JSON audit'e düşülür.
	EventDBWriteFailed = "db_write_failed"
)

// Record, audit logundaki tek bir satırdır. Argümanlar ve hata metinleri
// yazılmadan önce çağıran tarafından redakte edilmiş olmalıdır.
type Record struct {
	Time      time.Time `json:"time"`
	SessionID string    `json:"session_id"`
	Event     string    `json:"event"`
	Step      int       `json:"step,omitempty"`

	Tool     string `json:"tool,omitempty"`
	CallID   string `json:"call_id,omitempty"`
	Args     string `json:"args,omitempty"`
	Decision string `json:"decision,omitempty"` // allowed | requires_approval | blocked
	Verdict  string `json:"verdict,omitempty"`  // approve | deny | session_allow | auto
	Outcome  string `json:"outcome,omitempty"`  // ok | error | denied | blocked | cancelled | unverified | …
	Error    string `json:"error,omitempty"`

	DurationMS int64  `json:"duration_ms,omitempty"`
	Redactions int    `json:"redactions,omitempty"`
	Truncated  bool   `json:"truncated,omitempty"`
	LogPath    string `json:"log_path,omitempty"`

	Model            string `json:"model,omitempty"`
	PromptTokens     int    `json:"prompt_tokens,omitempty"`
	CompletionTokens int    `json:"completion_tokens,omitempty"`
	TokenCountSource string `json:"token_count_source,omitempty"` // provider | estimate

	Detail string `json:"detail,omitempty"`
}

// Logger, eşzamanlı güvenli bir JSONL yazıcıdır. nil Logger hiçbir şey yazmaz.
type Logger struct {
	mu  sync.Mutex
	w   io.Writer
	c   io.Closer
	now func() time.Time
}

// New, w'ye yazan bir Logger döner.
func New(w io.Writer) *Logger {
	return &Logger{w: w, now: time.Now}
}

// Open, path'teki dosyaya ekleme kipinde yazan bir Logger döner; dizini
// gerekirse oluşturur. Dosya yalnızca sahibine okunabilir (0600).
func Open(path string) (*Logger, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("audit dizini oluşturulamadı: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("audit log açılamadı: %w", err)
	}
	l := New(f)
	l.c = f
	return l, nil
}

// Log, kaydı tek bir JSON satırı olarak yazar. Time boşsa doldurulur.
func (l *Logger) Log(r Record) error {
	if l == nil {
		return nil
	}
	if r.Time.IsZero() {
		r.Time = l.now().UTC()
	}
	line, err := json.Marshal(r)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	_, err = l.w.Write(append(line, '\n'))
	return err
}

// Close, alttaki dosyayı kapatır.
func (l *Logger) Close() error {
	if l == nil || l.c == nil {
		return nil
	}
	return l.c.Close()
}
