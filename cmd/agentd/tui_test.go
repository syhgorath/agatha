package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/creack/pty"

	"github.com/syhgorath/agatha/internal/llm"
)

// tuiScreen, sözde terminale yazılan her şeyi biriktirir.
type tuiScreen struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (s *tuiScreen) text() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

func (s *tuiScreen) wait(t *testing.T, want string) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if strings.Contains(s.text(), want) {
			return
		}
	}
	t.Fatalf("%q never appeared:\n%q", want, s.text())
}

// Gerçek bir sözde terminalde: onay, canlı ve maskeli çıktı, ikinci istek,
// durdurma ve terminalin eski haline dönmesi.
func TestTUIEndToEnd(t *testing.T) {
	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Skip(err)
	}
	defer ptmx.Close()
	defer tty.Close()
	pty.Setsize(ptmx, &pty.Winsize{Rows: 40, Cols: 160})
	t.Setenv("NO_COLOR", "1")
	t.Setenv("TERM", "xterm")

	const apiKey = "yerel-anahtar-12345" // biçimi tanınmayan, yalnızca değeri bilinen sır
	t.Setenv("OPENAI_API_KEY", apiKey)
	secret := "ghp_" + strings.Repeat("a1", 18)
	var mu sync.Mutex
	var requests [][]llm.Message
	hang := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages []llm.Message }
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") || json.NewDecoder(r.Body).Decode(&req) != nil {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		requests = append(requests, req.Messages)
		n := len(requests)
		mu.Unlock()
		msg := llm.Message{Role: llm.RoleAssistant}
		switch n {
		case 1:
			args, _ := json.Marshal(map[string]string{"command": "touch yeni.txt; echo CANLI; echo " + secret[:20] + `""` + secret[20:] + `; echo yerel-""anahtar-12345`})
			msg.ToolCalls = []llm.ToolCall{{ID: "c1", Type: "function", Function: llm.FunctionCall{Name: "bash_exec", Arguments: string(args)}}}
		case 2:
			msg.Content = "BIRINCI bitti"
		case 3:
			msg.Content = "IKINCI bitti"
		default:
			select {
			case <-hang:
			case <-r.Context().Done():
			}
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": msg}}})
	}))
	defer srv.Close()
	defer close(hang)

	screen := &tuiScreen{}
	go func() {
		b := make([]byte, 8192)
		for {
			n, err := ptmx.Read(b)
			screen.mu.Lock()
			screen.buf.Write(b[:n])
			screen.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	ws, dir := t.TempDir(), t.TempDir()
	code := make(chan int, 1)
	go func() {
		code <- run(context.Background(), []string{"tui", "--ollama-url", srv.URL, "--workspace", ws, "--db", filepath.Join(dir, "a.db"),
			"--audit-log", "", "--log-dir", dir, "dosya oluştur"}, runEnv{stdin: tty, stdout: tty, stderr: io.Discard, interactive: true})
	}()
	send := func(s string) { io.WriteString(ptmx, s) }

	screen.wait(t, "ONAY GEREKİYOR")
	if _, err := os.Stat(filepath.Join(ws, "yeni.txt")); err == nil {
		t.Fatal("the command ran without approval")
	}
	time.Sleep(800 * time.Millisecond) // kart belirirken yazılan tuşlar sayılmaz
	send("a\r")
	screen.wait(t, "BIRINCI bitti")
	screen.wait(t, "[REDACTED_SECRET]")
	screen.wait(t, "[çıkış kodu 0]")
	if s := screen.text(); !strings.Contains(s, "CANLI") || strings.Contains(s, secret) || strings.Contains(s, apiKey) {
		t.Fatalf("live output: %q", s)
	}
	if _, err := os.Stat(filepath.Join(ws, "yeni.txt")); err != nil {
		t.Fatal(err)
	}

	send("devam et\r")
	screen.wait(t, "IKINCI bitti")
	mu.Lock()
	if last := requests[2]; !strings.Contains(last[len(last)-1].Content, "devam et") || len(last) < 5 {
		t.Errorf("the second request lost the conversation: %+v", last)
	}
	mu.Unlock()

	send("takıl\r")
	screen.wait(t, "takıl")
	for {
		mu.Lock()
		n := len(requests)
		mu.Unlock()
		if n == 4 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	send("\x03")
	screen.wait(t, "Durduruldu.")
	send("\x03")
	select {
	case c := <-code:
		if c != 0 {
			t.Fatalf("exit %d", c)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Ctrl-C did not quit")
	}
	screen.wait(t, "\x1b[?1049l")
}

func TestTUINeedsATerminal(t *testing.T) {
	e, _, errOut := env("", false)
	if code := run(context.Background(), []string{"tui"}, e); code != 2 || !strings.Contains(errOut.String(), "terminalde çalışır") {
		t.Fatalf("code=%d %s", code, errOut)
	}
}
