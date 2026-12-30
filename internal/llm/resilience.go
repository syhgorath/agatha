package llm

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// RetryPolicy, geçici sağlayıcı hatalarında yeniden deneme ayarıdır
// (docs/specs/configuration-schema.md: router.retry).
type RetryPolicy struct {
	MaxAttempts int             // ilk deneme dahil
	Backoff     []time.Duration // deneme sonrası beklemeler; sonuncusu tekrar kullanılır
}

// DefaultRetry: 3 deneme, aralarında 1 sn ve 3 sn bekleme.
var DefaultRetry = RetryPolicy{MaxAttempts: 3, Backoff: []time.Duration{time.Second, 3 * time.Second, 10 * time.Second}}

// MaxRetryAfter, sunucunun Retry-After isteğine uyulacak en uzun beklemedir;
// daha uzun bir isteği beklemek yerine hata dönülür.
const MaxRetryAfter = 60 * time.Second

// IsRetryable, hatanın geçici olup olmadığını söyler: 429, 5xx ve ağ/zaman
// aşımı hataları. 400 gibi istemci hataları yeniden denemeyle düzelmez.
func IsRetryable(err error) bool {
	var api *APIError
	if errors.As(err, &api) {
		return api.Retryable()
	}
	var tr *TransportError
	return errors.As(err, &tr)
}

// ErrCircuitOpen, devre kesici açıkken sağlayıcıya gidilmeden döner.
var ErrCircuitOpen = errors.New("model server unavailable (circuit breaker open)")

// ErrUnusableReply, sunucunun yanıt verdiği ama yanıtın kullanılamadığı
// durumdur: model reddetti ya da yanıt yarıda kesildi. Aynı isteği yinelemek
// işe yaramaz; başka bir model deneyebilir.
var ErrUnusableReply = errors.New("unusable reply")

// Breaker, art arda geçici hatalarda sağlayıcıyı bir süre denemeyi bırakan
// devre kesicidir (docs/specs/configuration-schema.md: router.circuit_breaker).
// Daemon'daki tüm oturumlar aynı sağlayıcı için tek bir Breaker paylaşır;
// eşzamanlı kullanıma uygundur.
//
// Kapalı → art arda Threshold başarısız deneme → açık (Cooldown boyunca
// sağlayıcıya gidilmez) → süre dolunca tek bir deneme isteğine izin verilir
// (yarı açık): başarılıysa kapanır, başarısızsa yeniden açılır.
type Breaker struct {
	Threshold int
	Cooldown  time.Duration
	now       func() time.Time

	mu        sync.Mutex
	failures  int
	openUntil time.Time
	trial     bool // yarı açıkta deneme isteği sürüyor
}

// NewBreaker: varsayılan 3 hata / 60 sn.
func NewBreaker(threshold int, cooldown time.Duration) *Breaker {
	return &Breaker{Threshold: threshold, Cooldown: cooldown, now: time.Now}
}

// Allow, isteğin yapılıp yapılamayacağını söyler.
func (b *Breaker) Allow() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.failures < b.Threshold {
		return nil
	}
	now := b.now()
	if now.Before(b.openUntil) || b.trial {
		wait := b.openUntil.Sub(now).Round(time.Second)
		if wait < 0 {
			wait = 0
		}
		return fmt.Errorf("%w after %d consecutive failures; retry in %s", ErrCircuitOpen, b.failures, wait)
	}
	b.trial = true // yarı açık: tek deneme
	return nil
}

// Success, başarılı bir isteği bildirir; devre kapanır.
func (b *Breaker) Success() {
	b.mu.Lock()
	b.failures, b.trial = 0, false
	b.mu.Unlock()
}

// release, sonucu bilinmeyen (iptal edilmiş) bir deneme isteğinin hakkını bırakır.
func (b *Breaker) release() {
	b.mu.Lock()
	b.trial = false
	b.mu.Unlock()
}

// Release, sonucu bilinmeyen (ör. kullanıcının iptal ettiği) bir isteğin
// yarı açık deneme hakkını bırakır; başarı ya da hata sayılmaz.
func (b *Breaker) Release() { b.release() }

// Failure, geçici bir hatayı bildirir.
func (b *Breaker) Failure() {
	b.mu.Lock()
	b.failures++
	b.trial = false
	if b.failures >= b.Threshold {
		b.openUntil = b.now().Add(b.Cooldown)
	}
	b.mu.Unlock()
}

// Resilient, bir sağlayıcıyı yeniden deneme ve devre kesiciyle sarar.
type Resilient struct {
	Inner   Provider
	Retry   RetryPolicy
	Breaker *Breaker // nil: devre kesici yok
	// Limit, yalnızca istek sürerken tutulur; sıra beklemek isteğin zaman
	// aşımından sayılmaz, yeniden deneme beklemesi sırayı tutmaz.
	Limit Semaphore
	// OnRetry, beklemeden önce çağrılır (kullanıcıya uyarı, audit).
	OnRetry func(attempt int, wait time.Duration, err error)
	// sleep testlerde değiştirilir.
	sleep func(ctx context.Context, d time.Duration) error
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Complete, geçici hatalarda Retry politikasına göre yeniden dener. Bağlam
// iptal edildiyse (ör. Ctrl+C) ya da hata kalıcıysa hemen döner.
func (r *Resilient) Complete(ctx context.Context, messages []Message, tools []ToolDef) (*Completion, error) {
	max := r.Retry.MaxAttempts
	if max < 1 {
		max = 1
	}
	sleep := r.sleep
	if sleep == nil {
		sleep = sleepCtx
	}
	for attempt := 1; ; attempt++ {
		c, err := r.attempt(ctx, messages, tools)
		if errors.Is(err, ErrCircuitOpen) || errors.Is(err, errNotSent) {
			return nil, err
		}
		if err == nil {
			if r.Breaker != nil {
				r.Breaker.Success()
			}
			return c, nil
		}
		if ctx.Err() != nil {
			if r.Breaker != nil {
				r.Breaker.release() // iptal: sunucu hakkında bilgi yok, deneme hakkını bırak
			}
			return nil, err
		}
		if !IsRetryable(err) {
			// Sunucu yanıt verdi (ör. 400): ayakta. Yarı açık deneme takılı kalmasın.
			if r.Breaker != nil {
				r.Breaker.Success()
			}
			return nil, err
		}
		if r.Breaker != nil {
			r.Breaker.Failure()
		}
		if attempt >= max {
			return nil, fmt.Errorf("%w (gave up after %d attempts)", err, attempt)
		}
		wait := time.Duration(0)
		if n := len(r.Retry.Backoff); n > 0 {
			wait = r.Retry.Backoff[min(attempt-1, n-1)]
		}
		var api *APIError
		if errors.As(err, &api) && api.RetryAfter > wait {
			if api.RetryAfter > MaxRetryAfter {
				return nil, fmt.Errorf("%w (server asked to wait %s)", err, api.RetryAfter)
			}
			wait = api.RetryAfter
		}
		if r.OnRetry != nil {
			r.OnRetry(attempt, wait, err)
		}
		if err := sleep(ctx, wait); err != nil {
			return nil, err
		}
	}
}

// errNotSent, istek sıra beklerken iptal edildiğinde döner.
var errNotSent = errors.New("cancelled while waiting for the model server")

// attempt, sırasını bekleyip tek bir istek yapar.
func (r *Resilient) attempt(ctx context.Context, messages []Message, tools []ToolDef) (*Completion, error) {
	if err := r.Limit.Acquire(ctx); err != nil {
		return nil, fmt.Errorf("%w: %w", errNotSent, err)
	}
	defer r.Limit.Release()
	if r.Breaker != nil {
		if err := r.Breaker.Allow(); err != nil {
			return nil, err
		}
	}
	return r.Inner.Complete(ctx, messages, tools)
}

// ServerContextWindow, sarılan sağlayıcı destekliyorsa ona iletir.
func (r *Resilient) ServerContextWindow(ctx context.Context) (int, bool) {
	if p, ok := r.Inner.(ContextProber); ok {
		return p.ServerContextWindow(ctx)
	}
	return 0, false
}
