package security

import (
	"context"
	"errors"
	"fmt"
)

var (
	// ErrApprovalTimeout, onay süresi dolduğunda Approver'ın döndürdüğü hatadır;
	// oturum "paused" olarak kapanır.
	ErrApprovalTimeout = errors.New("approval timed out; session paused")
	// ErrAbandoned, duraklatılmış oturum süre içinde devam ettirilmediğinde döner;
	// oturum "abandoned" olarak kapanır.
	ErrAbandoned = errors.New("session abandoned: not resumed within the pause window")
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
	// EditValue doluysa kullanıcı onaylamadan önce bu değeri (ör. kabuk
	// komutunu) düzenleyebilir.
	EditValue string `json:"edit_value,omitempty"`
	// OnceOnly, bu çağrı için oturum boyu izin verilemeyeceğini söyler (ör.
	// metakarakterli komut, remember); arayüz bu seçeneği göstermemeli.
	OnceOnly bool `json:"once_only,omitempty"`
}

// Verdict, kullanıcının tek bir istek için verdiği karardır.
type Verdict string

const (
	VerdictApprove      Verdict = "approve"
	VerdictDeny         Verdict = "deny"
	VerdictSessionAllow Verdict = "session_allow" // onayla ve bu oturumda kapsamdaki benzerlerini sorma
	VerdictEdit         Verdict = "user_edited"   // kullanıcı düzenleyip onayladı (Response.Edited)
)

// Response, kullanıcının tek bir istek için yanıtıdır.
type Response struct {
	Verdict Verdict `json:"verdict"`
	Edited  string  `json:"edited,omitempty"` // yalnızca VerdictEdit için: EditValue'nun yeni hali
}

// Approver, onay bekleyen araç çağrılarını kullanıcıya tek bir etkileşimde
// (toplu onay kartı) sunar ve her istek için bir yanıt döner. Dönen dilim
// isteklerle aynı sırada ve aynı uzunlukta olmalıdır.
type Approver interface {
	Approve(ctx context.Context, reqs []ApprovalRequest) ([]Response, error)
}

// All, n istek için aynı kararı içeren bir yanıt dilimi döner.
func All(n int, v Verdict) []Response {
	out := make([]Response, n)
	for i := range out {
		out[i] = Response{Verdict: v}
	}
	return out
}

// DenyAll, etkileşimli bir kullanıcı olmadığında kullanılan ve her isteği
// reddeden onaylayıcıdır.
type DenyAll struct{}

func (DenyAll) Approve(_ context.Context, reqs []ApprovalRequest) ([]Response, error) {
	return All(len(reqs), VerdictDeny), nil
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

	// Oturum boyu izin (VerdictSessionAllow) kapsamı:
	//   Scope nil ve OnceOnly false: aracın tüm çağrıları (ör. edit_file),
	//   Scope dolu: yalnızca Scope'un kapsadığı komutlar,
	//   OnceOnly true: oturum izni verilemez, karar yalnızca bu çağrıyı onaylar.
	Scope    *CommandScope
	OnceOnly bool

	// Transactional, aracın başarısızlığının bir dosya yazımı hatası olduğunu
	// söyler (ör. edit_file): o zaman aynı adımdaki önceki değişiklikler de
	// checkpoint'e geri alınır. Kabuk komutunun sıfırdan farklı çıkış kodu
	// böyle sayılmaz.
	Transactional bool

	// Docs, yalnızca belge değiştiren bir düzenlemedir (ör. README.md): hiç test
	// çalıştırılmamış olması sorun sayılmaz.
	Docs bool

	// Check doluysa çağrı bir test komutudur; motor sonucunu izler.
	Check *TestCheck

	// EditValue ve Edit doluysa kullanıcı onay sırasında değeri düzenleyebilir;
	// Edit, düzenlenmiş değerden yeni argüman JSON'unu üretir.
	EditValue string
	Edit      func(edited string) (argsJSON string, err error)
}
