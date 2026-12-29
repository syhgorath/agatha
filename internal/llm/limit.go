package llm

import (
	"context"
	"net"
	"net/url"
)

// Semaphore, sağlayıcıya aynı anda giden istek sayısını sınırlar (llmSem,
// docs/architecture/03 §3). Daemon'daki tüm oturumlar aynısını paylaşır.
// nil Semaphore sınırsızdır.
type Semaphore chan struct{}

// NewSemaphore, en fazla n eşzamanlı isteğe izin verir.
func NewSemaphore(n int) Semaphore { return make(Semaphore, max(n, 1)) }

// Acquire, sıra gelene ya da bağlam iptal edilene kadar bekler.
func (s Semaphore) Acquire(ctx context.Context) error {
	if s == nil {
		return nil
	}
	select {
	case s <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Release, Acquire ile alınan hakkı bırakır.
func (s Semaphore) Release() {
	if s != nil {
		<-s
	}
}

// DefaultConcurrency, sağlayıcının varsayılan eşzamanlı istek sınırıdır. Yerel
// sunucu için 1'dir: ölçümde Ollama (OLLAMA_NUM_PARALLEL ayarlanmamışken)
// istekleri sırayla işledi; fazladan istek hızlandırmaz, sunucuda beklerken
// kendi zaman aşımını harcar.
func DefaultConcurrency(baseURL string) int {
	u, err := url.Parse(baseURL)
	if err != nil {
		return 1
	}
	if ip := net.ParseIP(u.Hostname()); u.Hostname() == "localhost" || u.Hostname() == "" || ip != nil && (ip.IsLoopback() || ip.IsPrivate()) {
		return 1
	}
	return 10
}
