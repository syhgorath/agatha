// Package router, her model çağrısını iki sağlayıcıdan birine yönlendirir:
// varsayılan (yerel) model ve kullanıcının isteğe bağlı tanımladığı güçlü
// model (docs/specs/product-behavior-and-eval-plan.md, bölüm 5). Karar için
// model çağrılmaz; kurallar deterministiktir.
package router

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/syhgorath/agatha/internal/llm"
)

// Mode, kullanıcının model katmanı seçimidir.
type Mode string

const (
	Auto       Mode = "auto"
	LocalOnly  Mode = "local"
	StrongOnly Mode = "strong"
)

// ValidateMode, değerin bilinen bir kip olduğunu denetler.
func ValidateMode(v string) error {
	if slices.Contains([]Mode{Auto, LocalOnly, StrongOnly}, Mode(v)) {
		return nil
	}
	return fmt.Errorf("geçersiz model-tier %q (geçerli: auto|local|strong)", v)
}

// ValidateTag, görev etiketinin boş ya da bilinen bir etiket olduğunu denetler.
func ValidateTag(v string) error {
	if v == "" || v == llm.TagArchitecture || v == llm.TagSecurity {
		return nil
	}
	return fmt.Errorf("geçersiz etiket %q (geçerli: %s|%s)", v, llm.TagArchitecture, llm.TagSecurity)
}

// Eşikler: docs/specs/configuration-schema.md, router.
const (
	LocalMaxTokens = 2500 // altında yerel
	StrongTokens   = 6000 // üstünde güçlü
	BusyEdits      = 3    // orta bantta son 3 turdaki düzenleme sayısı
)

// Route, otomatik kipte çağrının güçlü modele gidip gitmeyeceğini ve
// nedenini söyler.
func Route(s llm.Signals) (strong bool, reason string) {
	switch {
	case s.Failures >= llm.MaxFailures:
		return true, fmt.Sprintf("%d failures", s.Failures)
	case s.Stuck:
		return true, "failed earlier, tests have not passed yet"
	case s.Tag != "":
		return true, "tag " + s.Tag
	case s.Tokens > StrongTokens:
		return true, fmt.Sprintf("%d tokens of context", s.Tokens)
	case s.Tokens >= LocalMaxTokens && s.RecentEdits >= BusyEdits:
		return true, fmt.Sprintf("%d edits in the last turns", s.RecentEdits)
	}
	return false, "routine step"
}

// Model, yönlendirilebilen bir sağlayıcı ve adıdır.
type Model struct {
	llm.Provider
	Name string
}

// Router, llm.Provider olarak iki modeli birleştirir. Oturuma özel durum
// tutmaz; ana oturum ve alt ajanlar aynı Router'ı eşzamanlı kullanabilir.
type Router struct {
	Local, Strong Model
	Mode          Mode
	// Redact doluysa güçlü modele giden mesajlara uygulanır (uzak sunucu).
	Redact func(string) string
	// OnRoute, güçlü model seçildiğinde ya da yedeğe geçildiğinde çağrılır.
	OnRoute func(model, reason string, fallback error)
}

// Complete, çağrıyı seçilen modele yapar. Otomatik kipte seçilen modelin
// sunucusu geçici bir hata verirse (yeniden denemelerden sonra) diğer model
// denenir; model reddeder ya da yanıtı yarıda kesilirse de öyle. Kalıcı hatada (ör. yanlış anahtar) ve kilitli kipte denenmez:
// kullanıcı yapılandırma hatasını görmelidir.
func (r *Router) Complete(ctx context.Context, messages []llm.Message, tools []llm.ToolDef) (*llm.Completion, error) {
	strong, reason := r.Mode == StrongOnly, "locked by the user"
	if r.Mode == Auto {
		strong, reason = Route(llm.SignalsFrom(ctx))
	}
	c, err := r.call(ctx, strong, reason, nil, messages, tools)
	if err == nil || r.Mode != Auto || ctx.Err() != nil || !canFallBack(err) {
		return c, err
	}
	c, second := r.call(ctx, !strong, "fallback", err, messages, tools)
	if second != nil {
		return nil, fmt.Errorf("both models failed: %w; %w", err, second)
	}
	return c, nil
}

func canFallBack(err error) bool {
	return llm.IsRetryable(err) || errors.Is(err, llm.ErrCircuitOpen) || errors.Is(err, llm.ErrUnusableReply)
}

func (r *Router) call(ctx context.Context, strong bool, reason string, fallback error, messages []llm.Message, tools []llm.ToolDef) (*llm.Completion, error) {
	m := r.Local
	if strong {
		m = r.Strong
		if r.Redact != nil {
			messages = redacted(messages, r.Redact)
		}
	}
	if r.OnRoute != nil && (strong || fallback != nil) {
		r.OnRoute(m.Name, reason, fallback)
	}
	c, err := m.Complete(ctx, messages, tools)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", m.Name, err)
	}
	c.Model, c.Route = m.Name, reason
	return c, nil
}

// redacted, mesajların maskelenmiş bir kopyasını döner. Araç çıktıları zaten
// maskelidir; kullanıcının isteği ve modelin araç argümanları değildir.
func redacted(messages []llm.Message, redact func(string) string) []llm.Message {
	out := slices.Clone(messages)
	for i := range out {
		out[i].Content = redact(out[i].Content)
		out[i].ToolCalls = slices.Clone(out[i].ToolCalls)
		for j := range out[i].ToolCalls {
			f := &out[i].ToolCalls[j].Function
			f.Arguments = redact(f.Arguments)
		}
	}
	return out
}

// ServerContextWindow, modellerin bilinen en küçük bağlam penceresidir:
// konuşma her ikisine de sığmalıdır.
func (r *Router) ServerContextWindow(ctx context.Context) (size int, ok bool) {
	models := []Model{r.Local, r.Strong}
	switch r.Mode {
	case LocalOnly:
		models = models[:1]
	case StrongOnly:
		models = models[1:]
	}
	for _, m := range models {
		if p, is := m.Provider.(llm.ContextProber); is {
			if n, known := p.ServerContextWindow(ctx); known && (!ok || n < size) {
				size, ok = n, true
			}
		}
	}
	return size, ok
}
