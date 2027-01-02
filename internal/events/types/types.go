// Package types, katmanlar arası olay veri yolunun saf veri tiplerini içerir.
// Hiçbir iç pakete bağımlı değildir; böylece engine, tui, api gibi paketler
// döngüsel import oluşturmadan aynı tipleri paylaşabilir.
package types

import "time"

// Kind, olayın türüdür.
type Kind string

const (
	KindStateChanged      Kind = "StateChanged"
	KindToolCallRequested Kind = "ToolCallRequested"
	KindApprovalRequested Kind = "ApprovalRequested"
	KindOutputChunkRef    Kind = "OutputChunkRef"
	KindContextCompacted  Kind = "ContextCompacted"
	KindNodeStatusChanged Kind = "NodeStatusChanged"
	KindTokensUsed        Kind = "TokensUsed"
	KindJobsChanged       Kind = "JobsChanged"
)

// Envelope, veri yolunda taşınan versiyonlu olay zarfıdır.
type Envelope struct {
	ID        string    `json:"id"`
	SessionID string    `json:"session_id"`
	TraceID   string    `json:"trace_id"`
	Version   int       `json:"version"`
	Timestamp time.Time `json:"timestamp"`
	Kind      Kind      `json:"kind"`
	Payload   any       `json:"payload"`
}

// State, bir ajan oturumunun durum makinesindeki konumudur.
type State string

const (
	StateIdle            State = "IDLE"
	StateThinking        State = "THINKING"
	StateExecuting       State = "EXECUTING"
	StateWaitingApproval State = "WAITING_APPROVAL"
	StateCompleted       State = "COMPLETED"
	StateError           State = "ERROR"
)

// StateChanged (v1): oturum durum değişikliği.
type StateChanged struct {
	From State `json:"from"`
	To   State `json:"to"`
	Step int   `json:"step"`
}

// ToolCallRequested (v1): modelin istediği araç çağrısı, çalıştırılmadan önce.
type ToolCallRequested struct {
	CallID    string `json:"call_id"`
	Tool      string `json:"tool"`
	Arguments string `json:"arguments"`
	Step      int    `json:"step"`
}

// ApprovalItem, toplu onay kartındaki tek bir satırdır.
type ApprovalItem struct {
	CallID  string `json:"call_id"`
	Tool    string `json:"tool"`
	Summary string `json:"summary"`
	Risk    string `json:"risk"`
}

// ApprovalRequested (v1): kullanıcıdan tek etkileşimde onay istenen araç çağrıları.
type ApprovalRequested struct {
	Items []ApprovalItem `json:"items"`
	Step  int            `json:"step"`
}

// ContextCompacted (v1): bağlam penceresine sığmak için eski adımlar özetlendi ya da atıldı.
type ContextCompacted struct {
	Method       string `json:"method"` // summary | fallback
	BeforeTokens int    `json:"before_tokens"`
	AfterTokens  int    `json:"after_tokens"`
	Messages     int    `json:"messages"` // özetlenen/atılan mesaj sayısı
	Step         int    `json:"step"`
}

// TokensUsed (v1): oturum başladı ya da bir model çağrısı bütçeden harcadı.
type TokensUsed struct {
	Model  string `json:"model"`            // çağrıyı yanıtlayan model
	Spent  int    `json:"spent"`            // bu çalıştırmada bütçeye sayılan toplam
	Budget int    `json:"budget,omitempty"` // 0: sınırsız
	// Absorbed, harcaması bu toplama yeni eklenen alt ajan oturumudur.
	Absorbed string `json:"absorbed,omitempty"`
}

// Job, çalışan bir arka plan işidir.
type Job struct {
	ID      int    `json:"id"`
	Command string `json:"command"` // maskelenmiş
}

// JobsChanged (v1): bir arka plan işi başladı ya da bitti. Running o an
// çalışanların tamamıdır. Yalnızca yayınlanır, veritabanına yazılmaz.
type JobsChanged struct {
	Running []Job `json:"running"`
}

// NodeStatusChanged (v1): bir plan görevinin durumu değişti.
type NodeStatusChanged struct {
	Node  string `json:"node"`
	Title string `json:"title"`
	From  string `json:"from"`
	To    string `json:"to"`
	Note  string `json:"note,omitempty"`
}
