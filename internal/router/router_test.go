package router

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/syhgorath/agatha/internal/llm"
)

type fake struct {
	err    error
	calls  int
	got    []llm.Message
	window int
	cancel func()
}

func (f *fake) Complete(_ context.Context, m []llm.Message, _ []llm.ToolDef) (*llm.Completion, error) {
	f.calls++
	f.got = m
	if f.cancel != nil {
		f.cancel()
	}
	if f.err != nil {
		return nil, f.err
	}
	return &llm.Completion{}, nil
}

func (f *fake) ServerContextWindow(context.Context) (int, bool) { return f.window, f.window > 0 }

func TestRoute(t *testing.T) {
	for _, c := range []struct {
		s    llm.Signals
		want bool
	}{
		{llm.Signals{}, false},
		{llm.Signals{Tokens: 2499, RecentEdits: 9}, false},
		{llm.Signals{Tokens: 2500, RecentEdits: 3}, true},
		{llm.Signals{Tokens: 6000, RecentEdits: 2}, false},
		{llm.Signals{Tokens: 6001}, true},
		{llm.Signals{Failures: 1}, false},
		{llm.Signals{Failures: 2}, true},
		{llm.Signals{Stuck: true}, true},
		{llm.Signals{Tag: llm.TagSecurity}, true},
	} {
		if got, reason := Route(c.s); got != c.want || reason == "" {
			t.Errorf("Route(%+v) = %v %q, want %v", c.s, got, reason, c.want)
		}
	}
}

func TestComplete(t *testing.T) {
	down := &llm.APIError{StatusCode: 503}
	hard := llm.WithSignals(context.Background(), llm.Signals{Failures: 2})
	easy := context.Background()
	for _, c := range []struct {
		name          string
		mode          Mode
		ctx           context.Context
		local, strong error
		model         string // "": hata beklenir
		calls         [2]int
	}{
		{"routine", Auto, easy, nil, nil, "yerel", [2]int{1, 0}},
		{"escalated", Auto, hard, nil, nil, "güçlü", [2]int{0, 1}},
		{"local down", Auto, easy, down, nil, "güçlü", [2]int{1, 1}},
		{"local breaker open", Auto, easy, llm.ErrCircuitOpen, nil, "güçlü", [2]int{1, 1}},
		{"strong down", Auto, hard, nil, down, "yerel", [2]int{1, 1}},
		{"both down", Auto, easy, down, down, "", [2]int{1, 1}},
		{"strong refuses", Auto, hard, nil, llm.ErrUnusableReply, "yerel", [2]int{1, 1}},
		{"wrong key is reported", Auto, hard, nil, &llm.APIError{StatusCode: 401}, "", [2]int{0, 1}},
		{"locked local", LocalOnly, hard, nil, nil, "yerel", [2]int{1, 0}},
		{"locked local never leaves", LocalOnly, hard, down, nil, "", [2]int{1, 0}},
		{"locked strong", StrongOnly, easy, nil, nil, "güçlü", [2]int{0, 1}},
		{"locked strong down", StrongOnly, easy, nil, down, "", [2]int{0, 1}},
	} {
		local, strong := &fake{err: c.local}, &fake{err: c.strong}
		r := &Router{Local: Model{local, "yerel"}, Strong: Model{strong, "güçlü"}, Mode: c.mode}
		got, err := r.Complete(c.ctx, nil, nil)
		model := ""
		if err == nil {
			model = got.Model
			if got.Route == "" {
				t.Errorf("%s: no reason recorded", c.name)
			}
		}
		if model != c.model || [2]int{local.calls, strong.calls} != c.calls {
			t.Errorf("%s: model=%q calls=%d/%d err=%v", c.name, model, local.calls, strong.calls, err)
		}
	}
}

// Kullanıcı iptal ettiyse istek ikinci sunucuya gönderilmez.
func TestCancelledCallIsNotSentElsewhere(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	strong := &fake{}
	r := &Router{Local: Model{&fake{err: &llm.TransportError{Op: "x", Err: errors.New("y")}, cancel: cancel}, "a"}, Strong: Model{strong, "b"}, Mode: Auto}
	if _, err := r.Complete(ctx, nil, nil); err == nil || strong.calls != 0 {
		t.Fatalf("err=%v strong calls=%d", err, strong.calls)
	}
}

func TestStrongModelGetsRedactedCopy(t *testing.T) {
	msgs := []llm.Message{{Role: llm.RoleUser, Content: "GIZLI"},
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{Function: llm.FunctionCall{Arguments: `{"a":"GIZLI"}`}}}}}
	local, strong := &fake{err: llm.ErrCircuitOpen}, &fake{}
	r := &Router{Local: Model{local, "a"}, Strong: Model{strong, "b"}, Mode: Auto,
		Redact: func(s string) string { return strings.ReplaceAll(s, "GIZLI", "***") }}
	if _, err := r.Complete(context.Background(), msgs, nil); err != nil {
		t.Fatal(err)
	}
	if strong.got[0].Content != "***" || strong.got[1].ToolCalls[0].Function.Arguments != `{"a":"***"}` {
		t.Errorf("strong got %+v", strong.got)
	}
	if local.got[0].Content != "GIZLI" || msgs[0].Content != "GIZLI" || msgs[1].ToolCalls[0].Function.Arguments != `{"a":"GIZLI"}` {
		t.Error("the conversation itself was changed")
	}
}

func TestServerContextWindow(t *testing.T) {
	for _, c := range []struct {
		mode          Mode
		local, strong int
		want          int
	}{{Auto, 8192, 4096, 4096}, {Auto, 4096, 8192, 4096}, {Auto, 0, 4096, 4096}, {Auto, 8192, 0, 8192}, {LocalOnly, 8192, 4096, 8192}, {StrongOnly, 4096, 8192, 8192}, {Auto, 0, 0, 0}} {
		r := &Router{Local: Model{&fake{window: c.local}, "a"}, Strong: Model{&fake{window: c.strong}, "b"}, Mode: c.mode}
		if n, ok := r.ServerContextWindow(context.Background()); n != c.want || ok != (c.want > 0) {
			t.Errorf("%+v: %d %v", c, n, ok)
		}
	}
}

func TestValidate(t *testing.T) {
	if ValidateMode("auto") != nil || ValidateMode("") == nil || ValidateMode("cloud") == nil {
		t.Error("mode")
	}
	if ValidateTag("") != nil || ValidateTag("security") != nil || ValidateTag("x") == nil {
		t.Error("tag")
	}
}
