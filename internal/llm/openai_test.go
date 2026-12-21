package llm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestCompleteSendsRequestAndParsesToolCalls(t *testing.T) {
	var got chatRequest
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Method != http.MethodPost {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		auth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		w.Write([]byte(`{
			"choices":[{"message":{"role":"assistant","content":"","tool_calls":[
				{"id":"c1","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"go.mod\"}"}}]}}],
			"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`))
	}))
	defer srv.Close()

	c := NewClient(srv.URL+"/v1/", "secret", "m1", time.Second)
	tools := []ToolDef{{Type: "function", Function: FunctionDef{Name: "read_file"}}}
	out, err := c.Complete(context.Background(), []Message{{Role: RoleUser, Content: "hi"}}, tools)
	if err != nil {
		t.Fatal(err)
	}

	if got.Model != "m1" || got.Stream || len(got.Messages) != 1 || len(got.Tools) != 1 {
		t.Fatalf("bad request: %+v", got)
	}
	if auth != "Bearer secret" {
		t.Fatalf("auth header = %q", auth)
	}
	call := out.Message.ToolCalls[0]
	if call.ID != "c1" || call.Function.Name != "read_file" || call.Function.Arguments != `{"path":"go.mod"}` {
		t.Fatalf("bad tool call: %+v", call)
	}
	if out.Usage.TotalTokens != 15 {
		t.Fatalf("usage = %+v", out.Usage)
	}
}

func TestCompleteOmitsAuthWithoutKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h := r.Header.Get("Authorization"); h != "" {
			t.Errorf("unexpected auth header %q", h)
		}
		w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
	}))
	defer srv.Close()

	out, err := NewClient(srv.URL, "", "m", time.Second).Complete(context.Background(), nil, nil)
	if err != nil || out.Message.Content != "ok" || out.Usage != (Usage{}) {
		t.Fatalf("out=%+v err=%v", out, err)
	}
}

func TestCompleteErrors(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		body      string
		retryable bool
		apiErr    bool
	}{
		{"rate limited", 429, "slow down", true, true},
		{"server error", 503, "unavailable", true, true},
		{"bad request", 400, "bad model", false, true},
		{"empty choices", 200, `{"choices":[]}`, false, false},
		{"invalid json", 200, `{`, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(c.status)
				w.Write([]byte(c.body))
			}))
			defer srv.Close()

			_, err := NewClient(srv.URL, "", "m", time.Second).Complete(context.Background(), nil, nil)
			if err == nil {
				t.Fatal("expected error")
			}
			var apiErr *APIError
			if errors.As(err, &apiErr) != c.apiErr {
				t.Fatalf("APIError = %v, want %v (%v)", apiErr != nil, c.apiErr, err)
			}
			if c.apiErr && apiErr.Retryable() != c.retryable {
				t.Fatalf("retryable = %v, want %v", apiErr.Retryable(), c.retryable)
			}
		})
	}
}
