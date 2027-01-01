package engine

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/memory"
)

func TestTranscriptShowsOnlyWhatTheUserSaw(t *testing.T) {
	user := func(s string) llm.Message { return llm.Message{Role: llm.RoleUser, Content: s} }
	call := func(id, tool, args string) llm.ToolCall {
		return llm.ToolCall{ID: id, Type: "function", Function: llm.FunctionCall{Name: tool, Arguments: args}}
	}
	result := func(id, tool, s string) llm.Message {
		return llm.Message{Role: llm.RoleTool, ToolCallID: id, Content: WrapUntrusted(tool, s)}
	}
	got := Transcript([]llm.Message{
		{Role: llm.RoleSystem, Content: "kurallar"},
		user(notesPrefix + WrapUntrusted("AGENT.md", "gizli kalmalı") + "\n\n" + memoryPrefix + WrapUntrusted("project_memory", "not") + "\n\ntestleri düzelt"),
		{Role: llm.RoleAssistant, Content: "bakıyorum", ToolCalls: []llm.ToolCall{call("1", "bash_exec", `{"command":"go test"}`), call("2", "read_file", `{"path":"a.go"}`)}},
		result("1", "bash_exec", "exit_code: 1\n\tFAIL > x\n"),
		result("2", "read_file", "ERROR: NOT_FOUND: a.go"),
		user(msgEmptyReply),
		{Role: llm.RoleAssistant, Content: "hepsi geçti"},
		user("The last run of `go test` failed" + msgStillFailing),
		user("<conversation_summary>\nözet\n</conversation_summary>\n"),
		{Role: llm.RoleAssistant, Content: "ilk cevap"},
		user(memory.FollowUpPrefix + "şimdi de belgele"),
		// Kimlik yinelenebilir; sonuç son çağrınındır.
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{call("1", "edit_file", `{}`)}},
		result("1", "edit_file", msgDenied),
		user(msgResumed + "\n\nThe original request was:\ntestleri düzelt"),
		user(msgResumed + "\n\nThe original request was:\ntestleri düzelt" + extraPrefix + "acele et"),
		{Role: llm.RoleAssistant, Content: "son"},
	})
	want := []Entry{
		{Kind: EntryUser, Text: "testleri düzelt"},
		{Kind: EntryAnswer, Text: "bakıyorum"},
		{Kind: EntryTool, Tool: "bash_exec", Args: `{"command":"go test"}`, Output: "exit_code: 1\n\tFAIL > x"},
		{Kind: EntryTool, Tool: "read_file", Args: `{"path":"a.go"}`, Failed: true},
		{Kind: EntrySummary},
		{Kind: EntryAnswer, Text: "ilk cevap"},
		{Kind: EntryUser, Text: "şimdi de belgele"},
		{Kind: EntryTool, Tool: "edit_file", Args: `{}`, Failed: true},
		{Kind: EntryUser, Text: "acele et"},
		{Kind: EntryAnswer, Text: "son"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got:\n%+v\nwant:\n%+v", got, want)
	}
}

// Ekranda gösterilen ek talimat, Resume'un gerçekten yazdığı biçimden okunur.
func TestTranscriptReadsWhatResumeWrites(t *testing.T) {
	p := &scriptedProvider{replies: []llm.Message{{Role: llm.RoleAssistant, Content: "bitti"}}}
	e := New(p, &fakeTools{}, nil, Config{})
	if _, err := e.Resume(context.Background(), []llm.Message{{Role: llm.RoleUser, Content: "ilk"}}, "ek istek"); err != nil {
		t.Fatal(err)
	}
	var said []string
	for _, x := range Transcript(e.Messages()) {
		said = append(said, x.Kind+":"+x.Text)
	}
	if got := strings.Join(said, " "); got != "user:ilk user:ek istek answer:bitti" {
		t.Errorf("transcript = %q", got)
	}
}

// Plan ve konsey isteğine eklenen dosya listesi kullanıcının sözü değildir;
// proje notu varken de istek kaybolmaz.
func TestFirstRequestLeavesOutTheFileList(t *testing.T) {
	files := filesPrefix + WrapUntrusted("list_dir", "main.go")
	for _, before := range []string{"", notesPrefix + WrapUntrusted("AGENT.md", "not") + "\n\n"} {
		if got := FirstRequest(llm.Message{Role: llm.RoleUser, Content: before + "giriş ekranı ekle" + files}); got != "giriş ekranı ekle" {
			t.Errorf("request = %q", got)
		}
	}
	if got := FirstRequest(llm.Message{Content: "Files in the project:\nbunu açıkla"}); got != "Files in the project:\nbunu açıkla" {
		t.Errorf("the user's own text was cut: %q", got)
	}
}
