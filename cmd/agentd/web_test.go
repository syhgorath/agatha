package main

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// serve --web, kokpiti açar ve anahtarlı adresi terminale yazar; adres
// gerçekten çalışır ve daemon'la konuşur.
func TestServeWeb(t *testing.T) {
	dir, _ := os.MkdirTemp("/tmp", "agd")
	defer os.RemoveAll(dir)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"data":[{"id":"seçenek"}]}`))
	}))
	defer model.Close()
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan int, 1)
	var stderr syncBuffer
	go func() {
		served <- run(ctx, []string{"serve", "--web", "--web-addr", "127.0.0.1:0", "--ollama-url", model.URL, "--model", "öntanımlı", "--socket", filepath.Join(dir, "s"), "--audit-log", "", "--db", filepath.Join(dir, "a.db")},
			runEnv{stdin: strings.NewReader(""), stdout: io.Discard, stderr: &stderr})
	}()
	defer func() {
		cancel()
		select {
		case <-served:
		case <-time.After(5 * time.Second):
			t.Error("serve did not stop")
		}
	}()
	line := regexp.MustCompile(`web kokpiti: (http://127\.0\.0\.1:\d+/)#([0-9a-f]{64})\n`)
	var m []string
	for deadline := time.Now().Add(5 * time.Second); m == nil; time.Sleep(10 * time.Millisecond) {
		if m = line.FindStringSubmatch(stderr.String()); m == nil && time.Now().After(deadline) {
			t.Fatalf("no address:\n%s", stderr.String())
		}
	}
	for path, want := range map[string]string{"sessions": `"type":"sessions"`, "models": `"model":"öntanımlı","models":["seçenek"]`} {
		req, _ := http.NewRequest("GET", m[1]+"api/"+path, nil)
		req.Header.Set("Authorization", "Bearer "+m[2])
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if b, _ := io.ReadAll(resp.Body); resp.StatusCode != 200 || !strings.Contains(string(b), want) {
			t.Errorf("%s = %d %s", path, resp.StatusCode, b)
		}
	}
}

// Ağa açık bir adres reddedilir ve daemon geride soket bırakmadan çıkar.
func TestServeWebRefusesTheNetwork(t *testing.T) {
	dir, _ := os.MkdirTemp("/tmp", "agd")
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "s")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var stderr syncBuffer
	code := run(ctx, []string{"serve", "--web", "--web-addr", "0.0.0.0:0", "--socket", socket, "--audit-log", "", "--db", filepath.Join(dir, "a.db")},
		runEnv{stdin: strings.NewReader(""), stdout: io.Discard, stderr: &stderr})
	if code != 1 || !strings.Contains(stderr.String(), "127.0.0.1") {
		t.Fatalf("code = %d\n%s", code, stderr.String())
	}
	if _, err := os.Stat(socket); err == nil {
		t.Error("socket left behind")
	}
}

// Agatha.app çökerse stdin borusu kapanır; daemon geride kalıp soketi tutmaz.
func TestServeStopsWhenStdinCloses(t *testing.T) {
	dir, _ := os.MkdirTemp("/tmp", "agd")
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "s")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	stdin, parent := io.Pipe()
	served := make(chan int, 1)
	go func() {
		served <- run(ctx, []string{"serve", "--until-stdin-closes", "--socket", socket, "--audit-log", "", "--db", filepath.Join(dir, "a.db")},
			runEnv{stdin: stdin, stdout: io.Discard, stderr: io.Discard})
	}()
	for {
		if _, err := os.Stat(socket); err == nil {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("daemon did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case <-served:
		t.Fatal("stopped while stdin was open")
	case <-time.After(200 * time.Millisecond):
	}
	parent.Close()
	if code := <-served; code != 0 || ctx.Err() != nil {
		t.Fatalf("code = %d, ctx = %v", code, ctx.Err())
	}
	if _, err := os.Stat(socket); err == nil {
		t.Error("socket left behind")
	}
}

// Pencere çökünce log borusu da kopar; daemon yine de temizliğini bitirir.
func TestServeCleansUpWhenItsParentDies(t *testing.T) {
	home, _ := os.MkdirTemp("/tmp", "agd")
	defer os.RemoveAll(home)
	cmd := exec.Command(os.Args[0], "serve", "--until-stdin-closes")
	cmd.Env = append(os.Environ(), "AGENTD_TEST_MAIN=1", "HOME="+home, "AGENTD_SOCKET_PATH="+filepath.Join(home, "s"))
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	logs, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = w
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	w.Close()
	kill := time.AfterFunc(20*time.Second, func() { cmd.Process.Kill() })
	defer kill.Stop()
	for sc := bufio.NewScanner(logs); sc.Scan() && !strings.Contains(sc.Text(), "dinliyor"); {
	}
	pid := filepath.Join(home, ".agentd", "agentd.pid")
	if _, err := os.Stat(pid); err != nil {
		t.Fatal(err)
	}
	logs.Close()
	stdin.Close()
	if err := cmd.Wait(); err != nil {
		t.Errorf("exit: %v", err)
	}
	if _, err := os.Stat(pid); err == nil {
		t.Error("pid file left behind")
	}
}
