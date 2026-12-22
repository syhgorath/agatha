package llm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestServerContextWindow(t *testing.T) {
	cases := []struct {
		name   string
		model  string
		routes map[string]string // yol -> JSON gövde; olmayan yol 404
		want   int
		ok     bool
	}{
		{name: "ollama loaded model", model: "qwen3:8b",
			routes: map[string]string{"/api/ps": `{"models":[{"name":"other:1b","model":"other:1b","context_length":32768},{"name":"qwen3:8b","model":"qwen3:8b","context_length":4096}]}`},
			want:   4096, ok: true},
		{name: "ollama untagged name means latest", model: "qwen3",
			routes: map[string]string{"/api/ps": `{"models":[{"name":"qwen3:latest","model":"qwen3:latest","context_length":2048}]}`},
			want:   2048, ok: true},
		{name: "ollama model not loaded", model: "qwen3:8b",
			routes: map[string]string{"/api/ps": `{"models":[{"name":"other:1b","context_length":32768}]}`}},
		{name: "llama-server props", model: "anything",
			routes: map[string]string{"/props": `{"default_generation_settings":{"n_ctx":16384}}`},
			want:   16384, ok: true},
		{name: "llama-server top-level n_ctx", model: "anything",
			routes: map[string]string{"/props": `{"n_ctx":8192}`},
			want:   8192, ok: true},
		{name: "unsupported server", model: "gpt", routes: map[string]string{}},
		{name: "garbage body", model: "qwen3:8b", routes: map[string]string{"/api/ps": `not json`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, found := tc.routes[r.URL.Path]
				if r.Method != http.MethodGet || !found {
					http.NotFound(w, r)
					return
				}
				w.Write([]byte(body))
			}))
			defer srv.Close()
			// İstemciye OpenAI uyumlu /v1 adresi verilir; sorgu kök adrese gider.
			c := NewClient(srv.URL+"/v1", "", tc.model, time.Second)
			got, ok := c.ServerContextWindow(context.Background())
			if got != tc.want || ok != tc.ok {
				t.Fatalf("got (%d, %v), want (%d, %v)", got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestServerContextWindowUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	c := NewClient(url+"/v1", "", "m", time.Second)
	if n, ok := c.ServerContextWindow(context.Background()); ok {
		t.Fatalf("closed server reported %d", n)
	}
}

func TestValidateReasoningEffort(t *testing.T) {
	for _, v := range []string{"", "none", "low", "medium", "high"} {
		if err := ValidateReasoningEffort(v); err != nil {
			t.Errorf("%q rejected: %v", v, err)
		}
	}
	for _, v := range []string{"off", "false", "NONE", " none", "max"} {
		if ValidateReasoningEffort(v) == nil {
			t.Errorf("%q accepted", v)
		}
	}
}
