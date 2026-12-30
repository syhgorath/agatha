// Package daemon, ajan oturumlarını arka planda çalıştıran ve Unix domain
// socket üzerinden satır başına bir JSON mesajıyla konuşan sunucuyu içerir.
//
// Daemon ham kabuk komutu kabul etmez: her istek bir ajan oturumu başlatır
// ve tüm araç çağrıları motorun izin, onay, redaksiyon ve audit
// katmanlarından geçer.
//
// Akış:
//
//	istemci → {"type":"start", "prompt":..., "workspace":...}
//	sunucu  → {"type":"started", "session_id":...}
//	sunucu  → {"type":"event", ...} ... {"type":"approval_request", ...}
//	istemci → {"type":"approve", "session_id":..., "responses":[...]}
//	sunucu  → {"type":"result", ...} | {"type":"error", ...}
//
// Kesilmiş (paused/failed) bir oturum {"type":"resume", "session_id":...,
// "prompt": isteğe bağlı ek talimat} ile sürdürülür; akış start ile aynıdır.
//
// İstemci koparsa oturum sürer; "attach" ile yeniden bağlanılır. Tek
// seferlik istekler: "list", "cancel".
package daemon

import (
	"time"

	"github.com/syhgorath/agatha/internal/events/types"
	"github.com/syhgorath/agatha/internal/security"
)

// Mesaj türleri.
const (
	// İstemciden sunucuya.
	TypeStart   = "start"
	TypeAttach  = "attach"
	TypeApprove = "approve"
	TypeList    = "list"
	TypeCancel  = "cancel"
	TypeResume  = "resume" // kesilmiş oturumu kayıtlı geçmişinden sürdür (Faz 3b)

	// Sunucudan istemciye.
	TypeStarted         = "started"
	TypeEvent           = "event"
	TypeApprovalRequest = "approval_request"
	TypeExpiringSoon    = "approval_expiring_soon"
	TypeStatus          = "status"
	TypeResult          = "result"
	TypeError           = "error"
	TypeSessions        = "sessions"
	TypeOK              = "ok"
	TypeTerminal        = "terminal" // yalnızca Replay isteyen istemciye
)

// Hata kodları.
const (
	ErrCodeBusy     = "ERR_BUSY"      // workspace başka bir oturumda kullanılıyor
	ErrCodeNotFound = "ERR_NOT_FOUND" // böyle çalışan bir oturum yok
	ErrCodeBadReq   = "ERR_BAD_REQUEST"
	ErrCodeFailed   = "ERR_SESSION_FAILED"
)

// Message, protokoldeki tek bir satırdır. Kullanılan alanlar türe göre değişir.
type Message struct {
	Type      string `json:"type"`
	SessionID string `json:"session_id,omitempty"`

	// start
	Prompt    string `json:"prompt,omitempty"`
	Workspace string `json:"workspace,omitempty"`
	Model     string `json:"model,omitempty"`
	ReadOnly  bool   `json:"read_only,omitempty"`
	MaxSteps  int    `json:"max_steps,omitempty"`

	// Replay (start, resume, attach): oturumun geçmişini ve komut çıktısını da
	// gönder. Biten son oturumlara da böyle bağlanılabilir (web kokpiti).
	Replay bool `json:"replay,omitempty"`

	// onay. ApprovalID, isteğin kimliğidir; yanıtta verilirse yalnızca o istek
	// hâlâ bekliyorsa geçerlidir. Bayat bir ekran sonraki isteği onaylayamaz.
	ApprovalID string                     `json:"approval_id,omitempty"`
	Requests   []security.ApprovalRequest `json:"requests,omitempty"`
	Responses  []security.Response        `json:"responses,omitempty"`

	// olay ve sonuç
	Event  *types.Envelope `json:"event,omitempty"`
	Status string          `json:"status,omitempty"`
	Answer string          `json:"answer,omitempty"`
	Steps  int             `json:"steps,omitempty"`
	// Warning, sonucun doğrulanmadığını söyler (ör. son testler düştü).
	Warning string `json:"warning,omitempty"`
	// Source ve Line: komut çıktısının maskelenmiş bir satırı.
	Source string `json:"source,omitempty"`
	Line   string `json:"line,omitempty"`
	Error  string `json:"error,omitempty"`
	Code   string `json:"code,omitempty"`

	// list
	Sessions []SessionSummary `json:"sessions,omitempty"`
}

// SessionSummary, "list" yanıtındaki bir oturumdur.
type SessionSummary struct {
	ID        string    `json:"id"`
	Status    string    `json:"status"`
	Workspace string    `json:"workspace"`
	Model     string    `json:"model"`
	CreatedAt time.Time `json:"created_at"`
	Live      bool      `json:"live"`             // bu daemon'da çalışıyor
	Waiting   bool      `json:"waiting_approval"` // onay bekliyor
}
