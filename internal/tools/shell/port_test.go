package shell

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"
)

// TestListenHelper, test programının sunucu gibi davranan halidir: "ac"
// dosyası oluşunca boş bir portu dinler ve kapatılana kadar çalışır.
func TestListenHelper(t *testing.T) {
	if os.Getenv("AGATHA_LISTEN") == "" {
		t.Skip("yalnızca alt süreç olarak çalışır")
	}
	for range 1500 {
		if _, err := os.Stat("ac"); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile("hazir", []byte(l.Addr().String()), 0o600)
	time.Sleep(time.Minute)
}

func listener(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("lsof"); err != nil {
		t.Skip("lsof yok")
	}
	return fmt.Sprintf("AGATHA_LISTEN=1 exec '%s' -test.run '^TestListenHelper$'", os.Args[0])
}

var heard = regexp.MustCompile(`listening on: (127\.0\.0\.1:(\d+))`)

func TestModelLearnsWhereTheServerListens(t *testing.T) {
	b := jobTool(t)
	ctx := context.Background()
	if out, err := b.Execute(ctx, args("touch ac; "+listener(t), "background", true)); err != nil {
		t.Fatalf("start = %q %v", out, err)
	}
	var m []string
	for deadline := time.Now().Add(20 * time.Second); m == nil; time.Sleep(20 * time.Millisecond) {
		out := read(t, b.Jobs, `{"id":1}`)
		if m = heard.FindStringSubmatch(out); m == nil && time.Now().After(deadline) {
			t.Fatalf("output = %q", out)
		}
	}
	addr, port := m[1], m[2]

	// İstek gerçekten gönderilmez: yalnızca komutun metnine bakılır.
	if out, err := b.Execute(ctx, args("echo curl http://localhost:"+port+"/")); err != nil || strings.Contains(out, "NOTE") {
		t.Errorf("right port = %q %v", out, err)
	}
	if out, err := b.Execute(ctx, args("echo localhost:1")); err != nil {
		t.Errorf("not a request = %q %v", out, err)
	}
	if out, err := b.Execute(ctx, args("echo curl -H 'Host: localhost' http://127.0.0.1:"+port+"/")); err != nil {
		t.Errorf("a host name without a port = %q %v", out, err)
	}
	if _, err := b.Execute(ctx, args("echo curl http://localhost/")); err == nil || !strings.Contains(err.Error(), "uses port 80.") {
		t.Errorf("default port = %v", err)
	}
	// Doğru portun başı da yanlış porttur.
	for _, wrong := range []string{"1", port[:len(port)-1]} {
		command := args("echo curl http://localhost:" + wrong + "/")
		out, err := b.Execute(ctx, command)
		if err == nil || !strings.Contains(err.Error(), "WRONG_PORT") || !strings.Contains(err.Error(), "uses port "+wrong+".") || !strings.Contains(err.Error(), addr) {
			t.Errorf("wrong port %s = %v", wrong, err)
		}
		if !strings.Contains(out, "exit_code: 0") || !strings.Contains(out, "curl http://localhost:"+wrong) {
			t.Errorf("the output was lost: %q", out)
		}
		if out, err := b.Execute(ctx, command); err != nil { // kullanıcının başka bir sunucusu olabilir
			t.Errorf("repeated = %q %v", out, err)
		}
	}
	b.Jobs.Stop(1)
	if out, err := b.Execute(ctx, args("echo curl http://localhost:2/")); err != nil {
		t.Errorf("after the job stopped = %q %v", out, err)
	}
}

// Geç açılan sunucunun adresi, açıldıktan sonraki ilk komutla bir kez söylenir.
func TestLateServerIsAnnouncedOnce(t *testing.T) {
	b := jobTool(t)
	ctx := context.Background()
	if out, err := b.Execute(ctx, args(listener(t), "background", true)); err != nil || heard.MatchString(out) {
		t.Fatalf("start = %q %v", out, err)
	}
	if out, err := b.Execute(ctx, args("true")); err != nil || strings.Contains(out, "NOTE") {
		t.Errorf("before it listens = %q %v", out, err)
	}
	if out, err := b.Execute(ctx, args("touch ac; for i in $(seq 1000); do [ -s hazir ] && break; sleep 0.02; done")); err != nil || !strings.Contains(out, "NOTE: background job 1 ") || !heard.MatchString(out) {
		t.Errorf("first command after it listens = %q %v", out, err)
	}
	if out, err := b.Execute(ctx, args("true")); err != nil || strings.Contains(out, "NOTE") {
		t.Errorf("announced twice: %q %v", out, err)
	}
}
