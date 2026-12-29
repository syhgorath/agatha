package pty

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

// İlk Ctrl-C'yi kaçıran bir komut için kabuk (ve ortamı) hemen feda edilmez.
func TestInterruptIsRepeated(t *testing.T) {
	testMissedInterrupts(t, `trap "trap - INT" INT`)
}

// Yoğun makinede görüldü (~200'de 1): yinelenen Ctrl-C de kaçabilir.
func TestInterruptIsRepeatedMoreThanOnce(t *testing.T) {
	testMissedInterrupts(t, `n=0; trap "n=\$((n+1)); [ \$n -lt 3 ] || exit 130" INT`)
}

// testMissedInterrupts, SIGINT'e verilen tuzakla direnen bir komutu keser;
// kabuk yeniden başlatılmamalıdır.
func testMissedInterrupts(t *testing.T, trap string) {
	t.Helper()
	ready := make(chan struct{}, 1)
	s, err := Start(Options{OnOutput: func(text string) {
		if strings.Contains(text, "hazır") {
			ready <- struct{}{}
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	dir := t.TempDir()
	if _, err := s.Run(context.Background(), "export KALICI=1", dir, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-ready
		cancel()
	}()
	res, _ := s.Run(ctx, `bash -c '`+trap+`; printf hazır; while :; do sleep 0.05; done'`, dir, 0)
	if res.Restarted {
		t.Error("the shell was restarted after missed Ctrl-C keys")
	}
	if res, err := s.Run(context.Background(), `printf "[$KALICI]"`, dir, 10*time.Second); err != nil || res.Output != "[1]" {
		t.Fatalf("%+v, %v", res, err)
	}
}

// CI'da görüldü: Ctrl-C, kabuk bir süreci başlatırken gelirse süreç sinyali
// kaçırıp yaşar; kabuk bir işaret yazıp onu beklemeye başlar ve sonraki komut
// askıda kalırdı. Yarış olasılıksaldır (Linux'ta kesmelerin ~%0,4'ü), bu yüzden
// kesme farklı gecikmelerle çok kez denenir.
func TestNextCommandRunsAfterInterruptDuringFork(t *testing.T) {
	stop := time.Now().Add(2 * time.Second)
	var wg sync.WaitGroup
	for w := range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			started := make(chan struct{}, 1)
			s, err := Start(Options{OnOutput: func(text string) {
				if strings.Contains(text, "bas") {
					started <- struct{}{}
				}
			}})
			if err != nil {
				t.Error(err)
				return
			}
			defer s.Close()
			dir := t.TempDir()
			for i := 0; time.Now().Before(stop); i++ {
				ctx, cancel := context.WithCancel(context.Background())
				go func() {
					<-started
					time.Sleep(time.Duration((i*7+w)%60) * 50 * time.Microsecond)
					cancel()
				}()
				s.Run(ctx, "printf bas; sleep 60", dir, 0)
				if res, err := s.Run(context.Background(), "printf son", dir, 10*time.Second); err != nil || res.Output != "son" {
					t.Errorf("round %d: %+v, %v", i, res, err)
					return
				}
			}
		}()
	}
	wg.Wait()
}
