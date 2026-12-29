package llm

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type slowProvider struct {
	now, max atomic.Int32
	err      error
}

func (p *slowProvider) Complete(ctx context.Context, _ []Message, _ []ToolDef) (*Completion, error) {
	n := p.now.Add(1)
	defer p.now.Add(-1)
	for m := p.max.Load(); n > m && !p.max.CompareAndSwap(m, n); m = p.max.Load() {
	}
	select {
	case <-time.After(time.Minute):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return &Completion{}, p.err
}

func TestLimitBoundsConcurrentRequests(t *testing.T) {
	for limit, want := range map[int]time.Duration{1: 4 * time.Minute, 2: 2 * time.Minute} {
		synctest.Test(t, func(t *testing.T) {
			p := &slowProvider{}
			r := &Resilient{Inner: p, Limit: NewSemaphore(limit)}
			start := time.Now()
			var wg sync.WaitGroup
			for range 4 {
				wg.Go(func() {
					if _, err := r.Complete(context.Background(), nil, nil); err != nil {
						t.Error(err)
					}
				})
			}
			wg.Wait()
			if got := time.Since(start); int(p.max.Load()) != limit || got != want {
				t.Errorf("limit %d: max=%d took=%s, want %s", limit, p.max.Load(), got, want)
			}
		})
	}
}

// Yeniden denemeyi bekleyen bir istek sırayı tutmaz; sıra beklerken iptal
// edilen bir istek ne gönderilir ne de devre kesiciye hata yazar.
func TestLimitIsFreeDuringBackoffAndCancellable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		limit := NewSemaphore(1)
		failing := &Resilient{Inner: &slowProvider{err: &TransportError{Op: "x", Err: errors.New("koptu")}}, Limit: limit,
			Retry: RetryPolicy{MaxAttempts: 2, Backoff: []time.Duration{time.Hour}}}
		go failing.Complete(context.Background(), nil, nil)
		time.Sleep(2 * time.Minute) // ilk deneme bitti, bir saatlik bekleme sürüyor
		if err := limit.Acquire(contextWithTimeout(t, time.Second)); err != nil {
			t.Fatal("the slot is held during backoff")
		}

		p, b := &slowProvider{}, NewBreaker(1, time.Hour)
		if _, err := (&Resilient{Inner: p, Limit: limit, Breaker: b}).Complete(contextWithTimeout(t, time.Second), nil, nil); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v", err)
		}
		if p.max.Load() != 0 || b.Allow() != nil {
			t.Fatal("a cancelled wait reached the server or the breaker")
		}
		limit.Release()
		time.Sleep(2 * time.Hour)
	})
}

func contextWithTimeout(t *testing.T, d time.Duration) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)
	return ctx
}

func TestDefaultConcurrency(t *testing.T) {
	for url, want := range map[string]int{
		"http://localhost:11434/v1": 1, "http://127.0.0.1:1/v1": 1, "http://[::1]:1/v1": 1, "http://192.168.1.5:11434/v1": 1, ":bozuk": 1,
		"https://api.openai.com/v1": 10,
	} {
		if got := DefaultConcurrency(url); got != want {
			t.Errorf("%s: %d, want %d", url, got, want)
		}
	}
}

// Sıra beklerken iptal edilen istek, süren yarı açık denemenin hakkını
// bırakmaz; yoksa toparlanmamış sunucuya ikinci bir deneme giderdi.
func TestCancelledWaitKeepsTheHalfOpenTrial(t *testing.T) {
	limit, b := NewSemaphore(1), NewBreaker(1, 0)
	b.Failure()
	if err := b.Allow(); err != nil { // başka bir istek deneme hakkını aldı
		t.Fatal(err)
	}
	limit.Acquire(context.Background())
	r := &Resilient{Inner: &slowProvider{}, Limit: limit, Breaker: b}
	if _, err := r.Complete(contextWithTimeout(t, 10*time.Millisecond), nil, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	if b.Allow() == nil {
		t.Fatal("the cancelled wait released another request's trial")
	}
}
