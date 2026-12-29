package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/syhgorath/agatha/internal/security"
)

// Kart ekrandayken gelen loglar sorudan sonra yazılır, kaybolmaz.
func TestLogsWaitWhileTheApprovalCardIsShown(t *testing.T) {
	var screen bytes.Buffer
	logs := &heldWriter{w: &screen}
	pr, pw := io.Pipe()
	a := newCLIApprover(pr, &screen)
	a.hold = logs.hold
	go func() {
		fmt.Fprintln(pw, "?") // geçersiz yanıt: soru yeniden sorulur
		fmt.Fprintln(logs, "başka alt ajan")
		fmt.Fprintln(pw, "a")
	}()
	if _, err := a.Approve(context.Background(), []security.ApprovalRequest{{Summary: "go test"}}); err != nil {
		t.Fatal(err)
	}
	if s := screen.String(); strings.Count(s, "başka alt ajan") != 1 || strings.Index(s, "başka") < strings.LastIndex(s, "onayla") {
		t.Fatalf("screen:\n%s", s)
	}
	fmt.Fprintln(logs, "sonra")
	if !strings.HasSuffix(screen.String(), "sonra\n") {
		t.Fatal("logs still held")
	}
}

func TestUnboundedNeverBlocksTheSender(t *testing.T) {
	in := make(chan int)
	out := unbounded(in)
	for i := range 1000 {
		in <- i // okuyan yok
	}
	close(in)
	n := 0
	for v := range out {
		if v != n {
			t.Fatalf("got %d, want %d", v, n)
		}
		n++
	}
	if n != 1000 {
		t.Fatalf("n = %d", n)
	}
}

func TestLLMLimitFlag(t *testing.T) {
	for _, c := range []struct {
		n    int
		url  string
		want int
	}{{0, defaultOllamaURL, 1}, {0, "https://api.example.com/v1", 10}, {4, defaultOllamaURL, 4}} {
		if got := cap(llmLimit(c.n, c.url)); got != c.want {
			t.Errorf("llmLimit(%d, %s) = %d, want %d", c.n, c.url, got, c.want)
		}
	}
}
