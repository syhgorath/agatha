package llm

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// seqProvider, sırayla verilen hataları döner; hata nil ise başarılı yanıt.
type seqProvider struct {
	errs  []error
	calls int
}

func (p *seqProvider) Complete(context.Context, []Message, []ToolDef) (*Completion, error) {
	i := p.calls
	p.calls++
	if i < len(p.errs) && p.errs[i] != nil {
		return nil, p.errs[i]
	}
	return &Completion{Message: Message{Role: RoleAssistant, Content: "ok"}}, nil
}

func netErr() error {
	return &TransportError{Op: "http request", Err: &net.OpError{Op: "dial", Err: errors.New("connection refused")}}
}
func apiErr(code int) error { return &APIError{StatusCode: code, Body: "x"} }

func resilient(p Provider, b *Breaker, waits *[]time.Duration) *Resilient {
	return &Resilient{Inner: p, Retry: DefaultRetry, Breaker: b,
		sleep: func(_ context.Context, d time.Duration) error { *waits = append(*waits, d); return nil }}
}

func TestRetryTransientErrors(t *testing.T) {
	for name, errs := range map[string][]error{
		"connection refused": {netErr(), netErr()},
		"429 then 503":       {apiErr(429), apiErr(503)},
	} {
		t.Run(name, func(t *testing.T) {
			p := &seqProvider{errs: errs}
			var waits []time.Duration
			c, err := resilient(p, nil, &waits).Complete(context.Background(), nil, nil)
			if err != nil || c.Message.Content != "ok" || p.calls != 3 {
				t.Fatalf("c=%v err=%v calls=%d", c, err, p.calls)
			}
			if len(waits) != 2 || waits[0] != time.Second || waits[1] != 3*time.Second {
				t.Fatalf("backoff = %v, want [1s 3s]", waits)
			}
		})
	}
}

func TestRetryGivesUpAfterMaxAttempts(t *testing.T) {
	p := &seqProvider{errs: []error{netErr(), netErr(), netErr(), nil}}
	var waits []time.Duration
	_, err := resilient(p, nil, &waits).Complete(context.Background(), nil, nil)
	if err == nil || p.calls != 3 || !strings.Contains(err.Error(), "gave up after 3 attempts") {
		t.Fatalf("err=%v calls=%d", err, p.calls)
	}
}

// 400 gibi kalıcı hatalar yeniden denenmez; Ctrl+C (iptal) de beklemez.
func TestNoRetryOnPermanentErrorOrCancel(t *testing.T) {
	p := &seqProvider{errs: []error{apiErr(400)}}
	var waits []time.Duration
	if _, err := resilient(p, nil, &waits).Complete(context.Background(), nil, nil); err == nil || p.calls != 1 || len(waits) != 0 {
		t.Fatalf("400: err=%v calls=%d waits=%v", err, p.calls, waits)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p = &seqProvider{errs: []error{netErr(), netErr()}}
	if _, err := resilient(p, nil, &waits).Complete(ctx, nil, nil); err == nil || p.calls != 1 {
		t.Fatalf("canceled: err=%v calls=%d", err, p.calls)
	}
}

func TestRetryHonorsRetryAfter(t *testing.T) {
	p := &seqProvider{errs: []error{&APIError{StatusCode: 429, RetryAfter: 7 * time.Second}}}
	var waits []time.Duration
	if _, err := resilient(p, nil, &waits).Complete(context.Background(), nil, nil); err != nil || len(waits) != 1 || waits[0] != 7*time.Second {
		t.Fatalf("err=%v waits=%v", err, waits)
	}
	// Çok uzun bir bekleme isteğinde beklemek yerine hata dönülür.
	p = &seqProvider{errs: []error{&APIError{StatusCode: 429, RetryAfter: 10 * time.Minute}}}
	waits = nil
	if _, err := resilient(p, nil, &waits).Complete(context.Background(), nil, nil); err == nil || len(waits) != 0 || p.calls != 1 {
		t.Fatalf("long Retry-After: err=%v waits=%v", err, waits)
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	cases := map[string]time.Duration{
		"":                              0,
		"5":                             5 * time.Second,
		"-3":                            0,
		"Wed, 23 Dec 2026 10:00:30 GMT": 30 * time.Second,
		"Wed, 23 Dec 2026 09:00:00 GMT": 0, // geçmiş
		"nonsense":                      0,
	}
	for in, want := range cases {
		if got := parseRetryAfter(in, now); got != want {
			t.Errorf("%q → %v, want %v", in, got, want)
		}
	}
}

// İstemci, Retry-After başlığını ve bağlantı hatalarını sınıflandırır.
func TestClientClassifiesErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "2")
		http.Error(w, "busy", http.StatusTooManyRequests)
	}))
	_, err := NewClient(srv.URL, "", "m", time.Second).Complete(context.Background(), nil, nil)
	var api *APIError
	if !errors.As(err, &api) || api.RetryAfter != 2*time.Second || !IsRetryable(err) {
		t.Fatalf("429: %v (%+v)", err, api)
	}
	url := srv.URL
	srv.Close()
	_, err = NewClient(url, "", "m", time.Second).Complete(context.Background(), nil, nil)
	if !IsRetryable(err) || !strings.HasPrefix(err.Error(), "http request:") {
		t.Fatalf("closed server: %v", err)
	}
	if IsRetryable(apiErr(400)) || IsRetryable(errors.New("other")) {
		t.Fatal("permanent errors classified as retryable")
	}
}

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

func TestBreakerOpensCoolsDownAndHalfOpens(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1000, 0)}
	b := NewBreaker(3, time.Minute)
	b.now = clk.now
	for i := 0; i < 3; i++ {
		if err := b.Allow(); err != nil {
			t.Fatalf("closed breaker refused attempt %d: %v", i, err)
		}
		b.Failure()
	}
	if err := b.Allow(); !errors.Is(err, ErrCircuitOpen) || !strings.Contains(err.Error(), "retry in 1m0s") {
		t.Fatalf("open breaker allowed: %v", err)
	}
	clk.t = clk.t.Add(61 * time.Second)
	if err := b.Allow(); err != nil {
		t.Fatalf("half-open trial refused: %v", err)
	}
	if err := b.Allow(); !errors.Is(err, ErrCircuitOpen) {
		t.Fatal("second concurrent trial allowed while half-open")
	}
	b.Failure() // deneme başarısız: yeniden açık
	if err := b.Allow(); !errors.Is(err, ErrCircuitOpen) {
		t.Fatal("breaker closed after failed trial")
	}
	clk.t = clk.t.Add(61 * time.Second)
	if err := b.Allow(); err != nil {
		t.Fatal(err)
	}
	b.Success()
	if err := b.Allow(); err != nil {
		t.Fatalf("breaker not closed after successful trial: %v", err)
	}
}

// Ölü sunucu: 3 denemeden sonra devre açılır; sonraki istek (ör. başka bir
// daemon oturumu) sunucuya gitmeden hemen hata alır.
func TestResilientOpensBreakerAndFailsFast(t *testing.T) {
	b := NewBreaker(3, time.Minute)
	dead := &seqProvider{errs: []error{netErr(), netErr(), netErr(), netErr()}}
	var waits []time.Duration
	if _, err := resilient(dead, b, &waits).Complete(context.Background(), nil, nil); err == nil {
		t.Fatal("dead server succeeded")
	}
	other := &seqProvider{}
	_, err := resilient(other, b, &waits).Complete(context.Background(), nil, nil)
	if !errors.Is(err, ErrCircuitOpen) || other.calls != 0 {
		t.Fatalf("err=%v calls=%d (must fail fast without contacting the server)", err, other.calls)
	}
}

// Yarı açık deneme kalıcı bir hatayla ya da iptalle biterse devre takılı kalmamalı.
func TestHalfOpenTrialIsReleased(t *testing.T) {
	for name, tc := range map[string]struct {
		err    error
		cancel bool
	}{"permanent error": {apiErr(400), false}, "canceled": {netErr(), true}} {
		t.Run(name, func(t *testing.T) {
			clk := &fakeClock{t: time.Unix(1000, 0)}
			b := NewBreaker(1, time.Minute)
			b.now = clk.now
			b.Allow()
			b.Failure()
			clk.t = clk.t.Add(2 * time.Minute)
			ctx, cancel := context.WithCancel(context.Background())
			if tc.cancel {
				cancel()
			}
			var waits []time.Duration
			resilient(&seqProvider{errs: []error{tc.err}}, b, &waits).Complete(ctx, nil, nil)
			cancel()
			p := &seqProvider{}
			if _, err := resilient(p, b, &waits).Complete(context.Background(), nil, nil); err != nil || p.calls != 1 {
				t.Fatalf("breaker stuck after %s trial: %v", name, err)
			}
		})
	}
}

func TestResilientForwardsContextProbe(t *testing.T) {
	var _ ContextProber = (*Resilient)(nil)
	r := &Resilient{Inner: &seqProvider{}}
	if _, ok := r.ServerContextWindow(context.Background()); ok {
		t.Fatal("non-probing inner reported a window")
	}
}
