package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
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

// Araç çağıramayan model seçilirse ajan hiçbir şey yapamaz; listede görünmez.
// Yetenekleri bilinmeyen model kalır.
func TestAgentModels(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Write([]byte(`{"data":[{"id":"a"},{"id":"embed"},{"id":"bilinmiyor"},{"id":"b"}]}`))
			return
		}
		var q struct{ Model string }
		json.NewDecoder(r.Body).Decode(&q)
		switch q.Model {
		case "a", "b":
			w.Write([]byte(`{"capabilities":["completion","tools"]}`))
		case "embed":
			w.Write([]byte(`{"capabilities":["embedding"]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := NewClient(srv.URL+"/v1", "", "a", time.Second)
	if got, err := c.AgentModels(context.Background()); err != nil || strings.Join(got, " ") != "a bilinmiyor b" {
		t.Errorf("models = %v, %v", got, err)
	}
	srv.Close()
	if got, err := c.AgentModels(context.Background()); err == nil {
		t.Errorf("server down: %v", got)
	}
}

type recorder struct{ paths []string }

func (r *recorder) RoundTrip(q *http.Request) (*http.Response, error) {
	r.paths = append(r.paths, q.URL.Path)
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"x"},{"id":"y"}]}`))}, nil
}

// Uzak sunucuya model başına istek gitmez.
func TestAgentModelsAsksARemoteServerOnce(t *testing.T) {
	rec := &recorder{}
	c := NewClient("https://api.example.com/v1", "", "x", time.Second)
	c.HTTPClient = &http.Client{Transport: rec}
	got, err := c.AgentModels(context.Background())
	if err != nil || len(got) != 2 || len(rec.paths) != 1 {
		t.Errorf("models = %v, %v; requests = %v", got, err, rec.paths)
	}
}
