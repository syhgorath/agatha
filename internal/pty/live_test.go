package pty

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

// Çıktı komut bitmeden gelir; kısa son satır da bekletilmez, iç işaret görünmez.
func TestLiveOutput(t *testing.T) {
	var mu sync.Mutex
	var live strings.Builder
	seen := make(chan struct{}, 1)
	s, err := Start(Options{OnOutput: func(text string) {
		mu.Lock()
		defer mu.Unlock()
		live.WriteString(text)
		if strings.Contains(live.String(), "başladı") {
			select {
			case seen <- struct{}{}:
			default:
			}
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if live.Len() != 0 {
		t.Fatalf("setup commands were shown: %q", live.String())
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		s.Run(ctx, `printf başladı; sleep 60`, t.TempDir(), 0)
	}()
	select {
	case <-seen:
	case <-time.After(10 * time.Second):
		t.Fatal("output did not arrive while the command was running")
	}
	cancel()
	<-ended

	mu.Lock()
	live.Reset()
	mu.Unlock()
	res, err := s.Run(context.Background(), `printf '\033[31mkırmızı\033[0m\nson'`, t.TempDir(), 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if got := strings.TrimSpace(live.String()); got != "kırmızı\nson" || res.Output != "kırmızı\nson" {
		t.Fatalf("live = %q, result = %q", got, res.Output)
	}
}

func TestTapHidesSplitMarker(t *testing.T) {
	const marker = "__AGENTD_DONE_12__"
	in := "bir __AG\r\n\x1b[1miki\x1b[0m\r\n\r\n" + marker + ":0\r\nsonraki"
	for size := 1; size <= len(in); size++ {
		var out strings.Builder
		p := tap{marker: []byte(marker), out: func(s string) { out.WriteString(s) }}
		for i := 0; i < len(in); i += size {
			p.write([]byte(in[i:min(i+size, len(in))]))
		}
		if out.String() != "bir __AG\niki\n\n" {
			t.Fatalf("size %d: %q", size, out.String())
		}
	}
}
