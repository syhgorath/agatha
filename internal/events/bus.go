// Package events, katmanlar arası tip korumalı olay veri yoludur.
//
// Yayın best-effort çalışır: bir tüketicinin hatası yayını yapan oturumu
// durdurmaz, yalnızca çağırana bildirilir.
package events

import (
	"context"
	"errors"
	"sync"

	"github.com/syhgorath/agatha/internal/events/types"
)

// Handler, bir olayı işleyen tüketicidir.
type Handler func(ctx context.Context, event types.Envelope) error

// Bus, olay türüne göre abonelik tutan eşzamanlı güvenli veri yoludur.
type Bus struct {
	mu       sync.RWMutex
	handlers map[types.Kind][]Handler
}

func NewBus() *Bus {
	return &Bus{handlers: make(map[types.Kind][]Handler)}
}

// Subscribe, verilen olay türüne bir tüketici ekler.
func (b *Bus) Subscribe(kind types.Kind, h Handler) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.handlers[kind] = append(b.handlers[kind], h)
}

// Publish, olayı o türe abone olan tüm tüketicilere sırayla iletir.
// Tüm tüketiciler çağrılır; hatalar birleştirilerek döndürülür.
func (b *Bus) Publish(ctx context.Context, event types.Envelope) error {
	b.mu.RLock()
	handlers := append([]Handler(nil), b.handlers[event.Kind]...)
	b.mu.RUnlock()

	var errs []error
	for _, h := range handlers {
		if err := h(ctx, event); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
