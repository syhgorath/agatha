package security

import (
	"context"
	"fmt"
)

// String, kararın audit loga yazılan adıdır.
func (d PolicyDecision) String() string {
	switch d {
	case PolicyAllowed:
		return "allowed"
	case PolicyRequiresApproval:
		return "requires_approval"
	case PolicyBlocked:
		return "blocked"
	default:
		return fmt.Sprintf("PolicyDecision(%d)", int(d))
	}
}

// Risk, onay kartında gösterilen risk seviyesidir.
type Risk string

const (
	RiskLow    Risk = "LOW"
	RiskMedium Risk = "MEDIUM"
	RiskHigh   Risk = "HIGH"
)

// ApprovalRequest, kullanıcıdan onay istenen tek bir araç çağrısıdır.
type ApprovalRequest struct {
	CallID  string `json:"call_id"`
	Tool    string `json:"tool"`
	Summary string `json:"summary"` // insan için tek satırlık açıklama, ör. "edit_file main.go (+3, -1)"
	Detail  string `json:"detail"`  // isteğe bağlı ayrıntı, ör. önizleme diff'i
	Risk    Risk   `json:"risk"`
}

// Verdict, kullanıcının tek bir istek için verdiği karardır.
type Verdict string

const (
	VerdictApprove      Verdict = "approve"
	VerdictDeny         Verdict = "deny"
	VerdictSessionAllow Verdict = "session_allow" // onayla ve bu oturumda aynı aracı bir daha sorma
)

// Approver, onay bekleyen araç çağrılarını kullanıcıya tek bir etkileşimde
// (toplu onay kartı) sunar ve her istek için bir karar döner. Dönen dilim
// isteklerle aynı sırada ve aynı uzunlukta olmalıdır.
type Approver interface {
	Approve(ctx context.Context, reqs []ApprovalRequest) ([]Verdict, error)
}

// DenyAll, etkileşimli bir kullanıcı olmadığında kullanılan ve her isteği
// reddeden onaylayıcıdır.
type DenyAll struct{}

func (DenyAll) Approve(_ context.Context, reqs []ApprovalRequest) ([]Verdict, error) {
	out := make([]Verdict, len(reqs))
	for i := range out {
		out[i] = VerdictDeny
	}
	return out, nil
}

// Assessment, bir araç çağrısının çalıştırılmadan önceki değerlendirmesidir.
type Assessment struct {
	Decision PolicyDecision
	Risk     Risk
	Summary  string // onay kartı için tek satır
	Detail   string // onay kartı için isteğe bağlı ayrıntı (diff önizlemesi)
	// Err doluysa çağrı hiç çalıştırılmaz ve kullanıcıya sorulmaz; hata
	// doğrudan modele bildirilir (ör. old_text dosyada bulunamadı).
	Err error
}
