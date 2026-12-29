package llm

import "context"

// Güçlü modeli gerektiren görev etiketleri.
const (
	TagArchitecture = "architecture"
	TagSecurity     = "security"
)

// Signals, motorun bir model çağrısı hakkında yönlendiriciye bildirdikleridir.
type Signals struct {
	Tag         string // görev etiketi; "": yok
	Tokens      int    // isteğin tahmini boyutu
	RecentEdits int    // son 3 turdaki edit_file çağrıları
	Failures    int    // art arda başarısızlık (aynı dosyanın düzenlemesi ya da bozuk araç çağrısı)
}

type signalsKey struct{}

// WithSignals, sinyalleri çağrının bağlamına ekler.
func WithSignals(ctx context.Context, s Signals) context.Context {
	return context.WithValue(ctx, signalsKey{}, s)
}

// SignalsFrom, bağlamdaki sinyalleri döner; yoksa boş değer.
func SignalsFrom(ctx context.Context) Signals {
	s, _ := ctx.Value(signalsKey{}).(Signals)
	return s
}
