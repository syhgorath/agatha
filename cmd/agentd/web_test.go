package main

import (
	"context"
	"io"
	"net/http"
	"os"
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
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan int, 1)
	var stderr syncBuffer
	go func() {
		served <- run(ctx, []string{"serve", "--web", "--web-addr", "127.0.0.1:0", "--socket", filepath.Join(dir, "s"), "--audit-log", "", "--db", filepath.Join(dir, "a.db")},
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
	req, _ := http.NewRequest("GET", m[1]+"api/sessions", nil)
	req.Header.Set("Authorization", "Bearer "+m[2])
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if b, _ := io.ReadAll(resp.Body); resp.StatusCode != 200 || !strings.Contains(string(b), `"type":"sessions"`) {
		t.Fatalf("sessions = %d %s", resp.StatusCode, b)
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
