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
// Plan ve konsey: modelle çalışan işlemler (Op*New, OpPlanRun, OpPlanChat,
// OpPlanRef, OpCouncilSay, OpCouncilLock) "op" alanı dolu bir start ile sıradan birer oturum olarak
// başlar; diğerleri tek seferlik "board" isteğidir.
//
// Kesilmiş (paused/failed) bir oturum {"type":"resume", "session_id":...,
// "prompt": isteğe bağlı ek talimat} ile sürdürülür; akış start ile aynıdır.
//
// İstemci koparsa oturum sürer; "attach" ile yeniden bağlanılır. Tek
// seferlik istekler: "list", "cancel", "history", "diff", "archive", "unarchive",
// "delete", "stop_job", "models", "projects", "folders", "plugins".
package daemon

import (
	"time"

	"github.com/syhgorath/agatha/internal/council"
	"github.com/syhgorath/agatha/internal/engine"
	"github.com/syhgorath/agatha/internal/events/types"
	"github.com/syhgorath/agatha/internal/git"
	"github.com/syhgorath/agatha/internal/planner"
	"github.com/syhgorath/agatha/internal/plugin"
	"github.com/syhgorath/agatha/internal/security"
	"github.com/syhgorath/agatha/internal/store"
)

// Mesaj türleri.
const (
	// İstemciden sunucuya.
	TypeStart   = "start"
	TypeAttach  = "attach"
	TypeApprove = "approve"
	TypeList    = "list"
	TypeCancel  = "cancel"
	TypeBoard   = "board" // plan ve konsey kayıtları; yanıtın türü de budur (Faz 6c)
	// Kayıtlı oturumlar. TypeHistory yanıtının türü de budur.
	TypeHistory   = "history"   // eski oturumun konuşması
	TypeDiff      = "diff"      // oturumun değiştirdiği dosyalar; yanıtın türü de budur
	TypeArchive   = "archive"   // listeden kaldır; session_id boşsa bitenlerin hepsi
	TypeUnarchive = "unarchive" // listeye geri getir
	TypeDelete    = "delete"    // bütün kayıtlarıyla kalıcı olarak sil
	TypeStopJob   = "stop_job"  // çalışan oturumun job_id numaralı arka plan işini durdur
	TypeResume    = "resume"    // kesilmiş oturumu kayıtlı geçmişinden sürdür (Faz 3b)
	// Yeni görev formu; yanıtın türü de budur.
	TypeModels   = "models"   // seçilebilecek modeller; model: varsayılan
	TypeProjects = "projects" // son kullanılan proje klasörleri
	TypeFolders  = "folders"  // workspace'in alt klasörleri; boşsa ev dizininin

	// TypePlugins, eklentileri listeler; op doluysa önce record_id adlı eklentiyi
	// açar ya da kapatır. Yanıtın türü de budur.
	TypePlugins = "plugins"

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

// Plan ve konsey işlemleri. Kaydı değiştiren board işlemlerinin adı
// "plan_" ya da "council_" ile komut satırındaki alt komuttan oluşur
// (plan_edit, plan_approve, council_decide …).
const (
	OpList        = "list"
	OpPlanShow    = "plan_show"
	OpCouncilShow = "council_show"

	// start ile.
	OpPlanNew     = "plan_new"
	OpPlanRun     = "plan_run"
	OpPlanChat    = "plan_chat" // Args: görev; Prompt: mesaj
	OpPlanRef     = "plan_ref"  // Args: görev; Prompt: adres, dosya ya da metin
	OpCouncilNew  = "council_new"
	OpCouncilSay  = "council_say"
	OpCouncilLock = "council_lock"
)

// plugins işlemleri.
const (
	OpPluginEnable  = "plugin_enable" // Digest: kullanıcının gördüğü halin özeti
	OpPluginDisable = "plugin_disable"
)

// Hata kodları.
const (
	ErrCodeBusy     = "ERR_BUSY"      // workspace başka bir oturumda kullanılıyor
	ErrCodeNotFound = "ERR_NOT_FOUND" // böyle çalışan bir oturum yok
	ErrCodeInUse    = "ERR_IN_USE"    // oturum çalışıyor; arşivlenemez, silinemez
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
	Goal      string `json:"goal,omitempty"` // oturum bu komut geçmeden bitmez; resume'da kayıtlı hedef geçerlidir

	JobID int `json:"job_id,omitempty"` // stop_job

	// Op, plan ya da konsey işlemidir; RecordID üzerinde çalıştığı kayıttır.
	// Son mesajda ikisi, açılacak kaydı gösterir.
	Op       string   `json:"op,omitempty"`
	RecordID string   `json:"record_id,omitempty"`
	Args     []string `json:"args,omitempty"` // board: komut satırındaki argümanlar; plan_chat, plan_ref: görev
	Deep     bool     `json:"deep,omitempty"` // plan_edit: dolaylı etkilenenler de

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
	Archived bool             `json:"archived,omitempty"` // istekte: arşivdekileri listele
	Query    string           `json:"query,omitempty"`    // list isteğinde: aranan kelimeler
	Sessions []SessionSummary `json:"sessions,omitempty"`

	// history. Cut: en eski parçalar mesaja sığmadı.
	History []engine.Entry `json:"history,omitempty"`
	Cut     bool           `json:"cut,omitempty"`
	// Usage, oturumun alt ajanlarıyla birlikte harcadığı tokendır.
	Usage []store.ModelUsage `json:"usage,omitempty"`

	// diff. Cut: bütün dosyalar mesaja sığmadı.
	Files []git.FileDiff `json:"files,omitempty"`
	Note  string         `json:"note,omitempty"` // DiffNoRepo | DiffExpired | DiffNow

	// models
	Models []string `json:"models,omitempty"`
	// projects: tam yollar; folders: workspace altındaki adlar (Cut: hepsi sığmadı).
	Folders []string `json:"folders,omitempty"`

	// plugins. Yanıtta Workspace, eklentilerin dizinidir.
	Plugins []plugin.Info `json:"plugins,omitempty"`
	Digest  string        `json:"digest,omitempty"`

	// board
	Plans    []PlanInfo    `json:"plans,omitempty"`
	Councils []CouncilInfo `json:"councils,omitempty"`
}

// SessionSummary, "list" yanıtındaki bir oturumdur.
type SessionSummary struct {
	ID        string    `json:"id"`
	Title     string    `json:"title,omitempty"` // ilk isteğin başı; kayıtlı değilse boş
	Status    string    `json:"status"`
	Workspace string    `json:"workspace"`
	Model     string    `json:"model"`
	CreatedAt time.Time `json:"created_at"`
	Live      bool      `json:"live"`             // bu daemon'da çalışıyor
	Waiting   bool      `json:"waiting_approval"` // onay bekliyor
}

// PlanInfo, kayıtlı bir plandır. Plan ve Waiting yalnızca tek kayıt istenince dolar.
type PlanInfo struct {
	ID        string              `json:"id"`
	Title     string              `json:"title"`
	CreatedAt time.Time           `json:"created_at"`
	Running   bool                `json:"running"`
	Done      int                 `json:"done"`
	Total     int                 `json:"total"`
	Plan      *planner.Plan       `json:"plan,omitempty"`
	Waiting   map[string][]string `json:"waiting,omitempty"` // görev → bitmesini beklediği görevler
}

// CouncilInfo, kayıtlı bir konseydir. Session yalnızca tek kayıt istenince dolar.
type CouncilInfo struct {
	ID        string           `json:"id"`
	Title     string           `json:"title"`
	CreatedAt time.Time        `json:"created_at"`
	Rounds    int              `json:"rounds"`
	MaxRounds int              `json:"max_rounds"`
	Open      int              `json:"open"`              // karar bekleyen öneri sayısı
	PlanID    string           `json:"plan_id,omitempty"` // doluysa kilitli
	Session   *council.Session `json:"session,omitempty"`
}
