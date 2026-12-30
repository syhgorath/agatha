package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/syhgorath/agatha/internal/llm"
)

type request struct {
	Model     string
	MaxTokens int `json:"max_tokens"`
	Stream    bool
	System    []struct{ Text string }
	Messages  []struct {
		Role    string
		Content []map[string]any
	}
	Tools []struct {
		Name        string
		InputSchema map[string]any `json:"input_schema"`
	}
	OutputConfig map[string]any `json:"output_config"`
}

// server, istekleri kaydeden ve handle ile yanıtlayan sahte API'dir.
func server(t *testing.T, handle func(n int, w http.ResponseWriter)) (*httptest.Server, *[]request, *[]http.Header) {
	t.Helper()
	var reqs []request
	var headers []http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req request
		if err := json.Unmarshal(body, &req); err != nil || r.URL.Path != "/v1/messages" {
			t.Errorf("%s: %v\n%s", r.URL, err, body)
		}
		reqs, headers = append(reqs, req), append(headers, r.Header)
		handle(len(reqs), w)
	}))
	t.Cleanup(srv.Close)
	return srv, &reqs, &headers
}

func event(w io.Writer, kind, data string) {
	fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, data)
}

// start, delta ve stop: akışın parçaları. Araç girdisi iki parçada gelir.
func start(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	event(w, "message_start", `{"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"claude","content":[],"stop_reason":null,"usage":{"input_tokens":10,"cache_read_input_tokens":100,"cache_creation_input_tokens":5,"output_tokens":1}}}`)
}

func text(w io.Writer, s string) {
	event(w, "content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
	event(w, "content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":%q}}`, s))
	event(w, "content_block_stop", `{"type":"content_block_stop","index":0}`)
}

func thinkAndCall(w io.Writer) {
	event(w, "content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`)
	event(w, "content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"imza"}}`)
	event(w, "content_block_stop", `{"type":"content_block_stop","index":0}`)
	event(w, "content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_1","name":"read_file","input":{}}}`)
	event(w, "content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"path\":"}}`)
	event(w, "content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"\"a.go\"}"}}`)
	event(w, "content_block_stop", `{"type":"content_block_stop","index":1}`)
}

func stop(w io.Writer, reason string) {
	event(w, "message_delta", fmt.Sprintf(`{"type":"message_delta","delta":{"stop_reason":%q,"stop_details":null},"usage":{"output_tokens":7}}`, reason))
	event(w, "message_stop", `{"type":"message_stop"}`)
}

func failure(w http.ResponseWriter, status int, kind, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	fmt.Fprintf(w, `{"type":"error","error":{"type":%q,"message":%q}}`, kind, msg)
}

func client(url string) *Client { return New(url, "anahtar", "claude-x", "low", time.Second) }

var question = []llm.Message{{Role: llm.RoleSystem, Content: "sistem"}, {Role: llm.RoleUser, Content: "soru"}}

func toolResult(id string) llm.Message {
	return llm.Message{Role: llm.RoleTool, ToolCallID: id, Content: "sonuç " + id}
}

func blockTypes(blocks []map[string]any) string {
	var out []string
	for _, b := range blocks {
		out = append(out, b["type"].(string))
	}
	return strings.Join(out, " ")
}

func TestCompleteToolLoop(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "baska")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "baska")
	t.Setenv("ANTHROPIC_CUSTOM_HEADERS", "X-Baska: 1")
	srv, reqs, headers := server(t, func(n int, w http.ResponseWriter) {
		start(w)
		if n == 1 {
			thinkAndCall(w)
			stop(w, "tool_use")
			return
		}
		text(w, "bitti")
		stop(w, "end_turn")
	})
	c := client(srv.URL)
	tools := []llm.ToolDef{{Type: "function", Function: llm.FunctionDef{Name: "read_file", Description: "oku",
		Parameters: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"],"additionalProperties":false}`)}}}

	got, err := c.Complete(context.Background(), question, tools)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Message.ToolCalls) != 1 || got.Message.ToolCalls[0].ID != "toolu_1" || got.Message.ToolCalls[0].Function != (llm.FunctionCall{Name: "read_file", Arguments: `{"path":"a.go"}`}) {
		t.Fatalf("tool call: %+v", got.Message)
	}
	if got.Usage != (llm.Usage{PromptTokens: 115, CompletionTokens: 7, TotalTokens: 122}) {
		t.Errorf("usage = %+v", got.Usage)
	}
	first := (*reqs)[0]
	if !first.Stream || first.Model != "claude-x" || first.MaxTokens != maxTokens || len(first.System) != 1 || first.System[0].Text != "sistem" ||
		len(first.Messages) != 1 || first.OutputConfig["effort"] != "low" {
		t.Errorf("request = %+v", first)
	}
	if schema := first.Tools[0].InputSchema; schema["type"] != "object" || schema["additionalProperties"] != false || fmt.Sprint(schema["required"]) != "[path]" || schema["properties"] == nil {
		t.Errorf("schema = %v", schema)
	}
	if h := (*headers)[0]; h.Get("Authorization") != "Bearer anahtar" || h.Get("X-Api-Key")+h.Get("X-Baska") != "" {
		t.Errorf("credentials from the environment were mixed in: %v", h)
	}

	// Düşünme bloğu değişmeden, araç çağrısının önünde geri gider.
	history := append(append([]llm.Message{}, question...), got.Message, toolResult("toolu_1"), llm.Message{Role: llm.RoleUser, Content: "not"})
	if got, err = c.Complete(context.Background(), history, tools); err != nil || got.Message.Content != "bitti" {
		t.Fatalf("%+v %v", got, err)
	}
	second := (*reqs)[1].Messages
	if len(second) != 3 || blockTypes(second[1].Content) != "thinking tool_use" || second[1].Content[0]["signature"] != "imza" {
		t.Fatalf("the thinking block was not replayed: %+v", second)
	}
	if second[2].Role != "user" || blockTypes(second[2].Content) != "tool_result text" {
		t.Errorf("tool results = %+v", second[2])
	}
}

// Yerel modelin yanıtları: boş metin, bozuk argüman, geçersiz kimlik.
func TestForeignHistory(t *testing.T) {
	srv, reqs, _ := server(t, func(_ int, w http.ResponseWriter) { start(w); text(w, "tamam"); stop(w, "end_turn") })
	call := func(id, args string) llm.ToolCall {
		return llm.ToolCall{ID: id, Type: "function", Function: llm.FunctionCall{Name: "grep", Arguments: args}}
	}
	history := append(append([]llm.Message{}, question...),
		llm.Message{Role: llm.RoleAssistant},
		llm.Message{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{call("a.1", `{"q":`), call("b", `{"q":"x"}`), call("c", `null`)}},
		toolResult("a.1"), toolResult("b"), toolResult("c"))
	if _, err := client(srv.URL).Complete(context.Background(), history, nil); err != nil {
		t.Fatal(err)
	}
	m := (*reqs)[0].Messages
	if len(m) != 3 || blockTypes(m[1].Content) != "tool_use tool_use tool_use" || blockTypes(m[2].Content) != "tool_result tool_result tool_result" {
		t.Fatalf("messages = %+v", m)
	}
	for i, b := range m[1].Content {
		if id := b["id"].(string); !toolIDRe.MatchString(id) || m[2].Content[i]["tool_use_id"] != id {
			t.Errorf("id %d: %v / %v", i, id, m[2].Content[i]["tool_use_id"])
		}
		if _, ok := b["input"].(map[string]any); !ok {
			t.Errorf("input %d is not an object: %v", i, b["input"])
		}
	}
}

// Konuşmanın başı değişince API eski düşünme bloklarını reddeder.
func TestStaleThinkingIsDroppedOnce(t *testing.T) {
	stale := "messages.1.content.0: Invalid `signature` in `thinking` block. The block is bound to a different conversation."
	srv, reqs, _ := server(t, func(n int, w http.ResponseWriter) {
		switch n {
		case 1:
			start(w)
			thinkAndCall(w)
			stop(w, "tool_use")
		case 2, 4:
			failure(w, 400, "invalid_request_error", stale)
		default:
			start(w)
			text(w, "tamam")
			stop(w, "end_turn")
		}
	})
	c := client(srv.URL)
	got, err := c.Complete(context.Background(), question, nil)
	if err != nil {
		t.Fatal(err)
	}
	history := append(append([]llm.Message{}, question...), got.Message, toolResult("toolu_1"))
	if got, err = c.Complete(context.Background(), history, nil); err != nil || got.Message.Content != "tamam" {
		t.Fatalf("%+v %v", got, err)
	}
	if n := len(*reqs); n != 3 || blockTypes((*reqs)[2].Messages[1].Content) != "tool_use" {
		t.Fatalf("%d requests: %+v", n, (*reqs)[n-1].Messages)
	}
	// Geri gönderilen blok yokken aynı hata yinelenmez.
	var api *llm.APIError
	if _, err = c.Complete(context.Background(), history, nil); !errors.As(err, &api) || api.StatusCode != 400 || len(*reqs) != 4 {
		t.Errorf("err = %v after %d requests", err, len(*reqs))
	}
}

func TestErrors(t *testing.T) {
	for _, c := range []struct {
		name      string
		handle    func(w http.ResponseWriter)
		retryable bool
		unusable  bool
		want      string
	}{
		{"rate limit", func(w http.ResponseWriter) {
			w.Header().Set("Retry-After", "7")
			failure(w, 429, "rate_limit_error", "yavaş")
		}, true, false, "yavaş"},
		{"bad key", func(w http.ResponseWriter) { failure(w, 401, "authentication_error", "invalid x-api-key") }, false, false, "[401]"},
		{"overloaded mid-stream", func(w http.ResponseWriter) {
			start(w)
			event(w, "error", `{"type":"error","error":{"type":"overloaded_error","message":"dolu"}}`)
		}, true, false, "dolu"},
		{"bad request mid-stream", func(w http.ResponseWriter) {
			start(w)
			event(w, "error", `{"type":"error","error":{"type":"invalid_request_error","message":"bozuk"}}`)
		}, false, false, "bozuk"},
		{"cut stream", func(w http.ResponseWriter) { start(w); text(w, "yarım") }, true, false, "before the reply was complete"},
		{"stalled stream", func(w http.ResponseWriter) {
			start(w)
			w.(http.Flusher).Flush()
			time.Sleep(1500 * time.Millisecond)
		}, true, false, "received no data"},
		{"no answer", func(http.ResponseWriter) { time.Sleep(1500 * time.Millisecond) }, true, false, "timeout"},
		{"refusal", func(w http.ResponseWriter) { start(w); stop(w, "refusal") }, false, true, "declined"},
		{"truncated tool call", func(w http.ResponseWriter) { start(w); thinkAndCall(w); stop(w, "max_tokens") }, false, true, "max_tokens"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			srv, reqs, _ := server(t, func(_ int, w http.ResponseWriter) { c.handle(w) })
			got, err := client(srv.URL).Complete(context.Background(), question, nil)
			srv.Close() // bekleyen isteğin kaydı bitsin
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %+v, err = %v", got, err)
			}
			if llm.IsRetryable(err) != c.retryable || errors.Is(err, llm.ErrUnusableReply) != c.unusable {
				t.Errorf("retryable=%v unusable=%v: %v", llm.IsRetryable(err), errors.Is(err, llm.ErrUnusableReply), err)
			}
			if len(*reqs) != 1 {
				t.Errorf("the SDK retried on its own: %d requests", len(*reqs))
			}
			var api *llm.APIError
			if c.name == "rate limit" && (!errors.As(err, &api) || api.RetryAfter != 7*time.Second) {
				t.Errorf("Retry-After was lost: %v", err)
			}
		})
	}
}

// Kimlik bilgisi hiç yoksa beklemek düzeltmez; kullanıcı nedenini görmelidir.
func TestNoCredentials(t *testing.T) {
	for _, k := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_PROFILE"} {
		t.Setenv(k, "")
	}
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("ANTHROPIC_CONFIG_DIR", dir)
	srv, reqs, _ := server(t, func(int, http.ResponseWriter) {})
	_, err := New(srv.URL, "", "claude-x", "", time.Second).Complete(context.Background(), question, nil)
	if err == nil || llm.IsRetryable(err) || len(*reqs) != 0 || !strings.Contains(err.Error(), "ANTHROPIC_API_KEY") {
		t.Errorf("%d requests, err = %v", len(*reqs), err)
	}
}

func TestRememberIsBounded(t *testing.T) {
	c := client("http://127.0.0.1")
	for i := range maxReplies + 10 {
		c.remember(fmt.Sprint(i), c.replies["yok"])
	}
	_, first := c.recall("0")
	_, last := c.recall(fmt.Sprint(maxReplies + 9))
	if len(c.replies) != maxReplies || len(c.order) != maxReplies || first || !last {
		t.Errorf("%d replies, %d keys, first=%v last=%v", len(c.replies), len(c.order), first, last)
	}
}
