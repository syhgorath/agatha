package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/syhgorath/agatha/internal/engine"
	"github.com/syhgorath/agatha/internal/events"
	"github.com/syhgorath/agatha/internal/security"
)

// waitRunner, release kapanınca biten bir oturumdur.
type waitRunner struct{ release chan struct{} }

func (r waitRunner) Run(context.Context, string) (*engine.Result, error) {
	<-r.release
	return &engine.Result{Answer: "bitti"}, nil
}

// Regresyon: son mesaj, oturum listeden silinmeden önce gidiyordu. Mesajı
// alan istemcinin iptali "ok" dönüyor, aynı workspace'te yeni oturumu
// "meşgul" hatası alıyordu (CI'da TestCancel aralıklı düştü). Kilit test
// boyunca tutulur: oturum silinemezken son mesaj da gitmemeli.
func TestFinalMessageFollowsCleanup(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "agd") // Unix soket yolu kısa olmalı
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	release := make(chan struct{})
	srv, err := Listen(Config{SocketPath: filepath.Join(dir, "s"),
		Build: func(context.Context, Message, string, security.Approver, *events.Bus, func(source, line string)) (Runner, string, func(), error) {
			return waitRunner{release}, "/ws", func() {}, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.ln.Close()
	req := Message{Type: TypeStart, Prompt: "p", Workspace: "/ws"}
	ss, err := srv.start(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	sub := ss.subscribe(false)

	srv.mu.Lock()
	close(release)
	select {
	case m := <-sub.ch:
		t.Errorf("%s was sent while the session was still registered", m.Type)
	case <-time.After(300 * time.Millisecond):
	}
	srv.mu.Unlock()
	if m, ok := <-sub.ch; ok && m.Type != TypeResult {
		t.Fatalf("final = %+v", m)
	}
	if srv.get(ss.id) != nil {
		t.Error("the finished session is still registered")
	}
	if _, err := srv.start(context.Background(), req); err != nil {
		t.Errorf("the workspace is still locked: %v", err)
	}
	srv.wg.Wait()
}
