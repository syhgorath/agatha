package engine

import (
	"context"
	"strings"
	"testing"

	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/security"
)

func TestRepeatedSuccessIsPointedOut(t *testing.T) {
	call := func(name, args, out string, mutating, test bool) *callState {
		cs := &callState{call: toolCall("c", name, args).ToolCalls[0], output: out, mutating: mutating}
		if test {
			cs.assess.Check = &security.TestCheck{}
		}
		return cs
	}
	read := call("read_file", `{"path":"a"}`, "1 | x", false, false)
	test := call("bash_exec", `{"command":"go test ./..."}`, "ok  \ta\t0.312s", true, true)
	cached := call("bash_exec", `{"command":"go test ./..."}`, "ok  \ta\t(cached)", true, true)
	edit := call("edit_file", `{"path":"a"}`, "güncellendi", true, false)
	for name, c := range map[string]struct {
		calls []*callState
		want  bool
	}{
		"same":              {[]*callState{read, read}, true},
		"first":             {[]*callState{read}, false},
		"first is empty":    {[]*callState{call("bash_exec", `{"command":"ls"}`, "", false, false)}, false},
		"other arguments":   {[]*callState{read, call("read_file", `{"path":"b"}`, "1 | x", false, false)}, false},
		"new output":        {[]*callState{read, call("read_file", `{"path":"a"}`, "1 | y", false, false)}, false},
		"edit in between":   {[]*callState{read, edit, read}, false},
		"test in between":   {[]*callState{read, test, read}, true},
		"test run again":    {[]*callState{test, cached}, true},
		"test after a fix":  {[]*callState{test, edit, cached}, false},
		"read in between":   {[]*callState{read, call("list_dir", `{}`, "a", false, false), read}, true},
		"same change twice": {[]*callState{edit, edit}, true},
	} {
		var r repeats
		note := ""
		for _, cs := range c.calls {
			note = r.observe(cs)
		}
		if (note != "") != c.want {
			t.Errorf("%s: note = %q", name, note)
		}
	}
}

// Model notu sonucun içinde görür; yeni istek sayımı baştan başlatır.
func TestRepeatNoteReachesTheModel(t *testing.T) {
	read := toolCall("r", "read_file", `{"path":"a"}`)
	p := &scriptedProvider{replies: []llm.Message{read, read, final("bitti"), read, final("bitti")}}
	e := New(p, &fakeTools{outputs: map[string]string{"read_file": "x"}}, nil, Config{})
	if _, err := e.Run(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Continue(context.Background(), "yeniden oku"); err != nil {
		t.Fatal(err)
	}
	var got []bool
	for _, m := range e.messages {
		if m.Role == llm.RoleTool {
			got = append(got, strings.Contains(m.Content, msgSuccessRepeat))
		}
	}
	if len(got) != 3 || got[0] || !got[1] || got[2] {
		t.Errorf("notes = %v", got)
	}
}
