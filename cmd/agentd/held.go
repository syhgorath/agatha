package main

import (
	"bytes"
	"io"
	"sync"
)

// heldWriter, onay kartı ekrandayken log satırlarını bekletir: paralel çalışan
// diğer alt ajanların logları soruyu ekrandan itmesin.
type heldWriter struct {
	mu   sync.Mutex
	w    io.Writer
	held bool
	buf  bytes.Buffer
}

func (h *heldWriter) Write(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.held {
		return h.buf.Write(p)
	}
	return h.w.Write(p)
}

// hold, yazılanları bekletmeye başlar; dönen işlev bekleyenleri yazar.
func (h *heldWriter) hold() (release func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.held = true
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.held = false
		_, _ = h.buf.WriteTo(h.w)
	}
}

// unbounded, in'i hiç bekletmeden okuyup sırayla iletir; in kapanınca kalanlar
// iletildikten sonra çıkış da kapanır.
func unbounded[T any](in <-chan T) <-chan T {
	out := make(chan T)
	go func() {
		defer close(out)
		var queue []T
		for in != nil || len(queue) > 0 {
			var send chan T
			var next T
			if len(queue) > 0 {
				send, next = out, queue[0]
			}
			select {
			case v, ok := <-in:
				if !ok {
					in = nil
					continue
				}
				queue = append(queue, v)
			case send <- next:
				queue = queue[1:]
			}
		}
	}()
	return out
}
