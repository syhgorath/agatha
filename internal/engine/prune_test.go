package engine

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/syhgorath/agatha/internal/audit"
	"github.com/syhgorath/agatha/internal/llm"
)

// step, bir araç çağrısı ve sonucudur; bütün çağrılar aynı kimliği taşır,
// çünkü motorun ürettiği kimlikler sonraki istekte yinelenir.
func pruneStep(tool, args, out string) []llm.Message {
	return []llm.Message{toolCall("c", tool, args), {Role: llm.RoleTool, ToolCallID: "c", Content: WrapUntrusted(tool, out)}}
}

func TestPruneStale(t *testing.T) {
	long := strings.Repeat("satır\n", 500)
	read := func(f string) []llm.Message { return pruneStep("read_file", `{"path":"`+f+`"}`, f+long) }
	part := func(f string) []llm.Message {
		return pruneStep("read_file", `{"path":"`+f+`","start_line":300}`, f+long)
	}
	edit := func(f, out string) []llm.Message { return pruneStep("edit_file", `{"path":"`+f+`"}`, out) }
	run := func(cmd, out string) []llm.Message { return pruneStep("bash_exec", `{"command":"`+cmd+`"}`, out) }
	fail := long + "ERROR: command exited with code 1"
	for _, c := range []struct {
		name  string
		steps [][]llm.Message
		want  []int // budanması beklenen adımlar
	}{
		{"a fixed file, one step later", [][]llm.Message{read("a"), edit("a", "ok"), read("b")}, []int{0}},
		{"the same file written another way", [][]llm.Message{read("./a"), edit("a", "ok"), read("b"), run("x", "ok")}, []int{0}},
		{"a file just edited is still in work", [][]llm.Message{read("a"), edit("a", "ok")}, nil},
		{"edits in a row need no new read", [][]llm.Message{read("a"), edit("a", "ok"), edit("a", "ok")}, nil},
		{"a failed edit keeps it in work", [][]llm.Message{read("a"), edit("a", "ok"), edit("a", "ERROR: x")}, nil},
		{"files not fixed yet stay", [][]llm.Message{read("a"), read("b"), edit("a", "ok"), run("x", "ok"), run("y", "ok")}, []int{0}},
		{"a failed edit changes nothing", [][]llm.Message{read("a"), edit("a", "ERROR: x"), run("x", "ok"), run("y", "ok")}, nil},
		{"a denied edit changes nothing", [][]llm.Message{read("a"), edit("a", msgDenied), run("x", "ok"), run("y", "ok")}, nil},
		{"read again after the edit", [][]llm.Message{read("a"), edit("a", "ok"), read("a"), run("x", "ok"), run("y", "ok")}, []int{0}},
		{"read twice", [][]llm.Message{read("a"), read("a")}, []int{0}},
		// Uzun dosyada "tamamı" yalnızca ilk satırları döner.
		{"another part of the file", [][]llm.Message{part("a"), read("a")}, nil},
		{"the same command again", [][]llm.Message{run("t", fail), run("t", fail)}, []int{0}},
		{"another command", [][]llm.Message{run("t", fail), run("u", fail)}, nil},
		{"the repeat never ran", [][]llm.Message{run("t", fail), run("t", msgCancelled)}, nil},
		{"other tools", [][]llm.Message{pruneStep("spawn_subagent", "{}", long), pruneStep("spawn_subagent", "{}", long)}, nil},
	} {
		var msgs []llm.Message
		for _, s := range c.steps {
			msgs = append(msgs, s...)
		}
		before := slices.Clone(msgs)
		got, saved := pruneStale(msgs, pruneBatch, pruneSettled)
		var pruned []int
		for i := range got {
			if got[i].Content == before[i].Content {
				continue
			}
			pruned = append(pruned, i/2)
			if was, is := historyOutcome(before[i].Content), historyOutcome(got[i].Content); was != is {
				t.Errorf("%s: outcome of step %d became %q, was %q", c.name, i/2, is, was)
			}
		}
		if !slices.Equal(pruned, c.want) || (saved > 0) != (len(c.want) > 0) || msgs[1].Content != before[1].Content {
			t.Errorf("%s: pruned %v (%d bytes), want %v", c.name, pruned, saved, c.want)
		}
		if again, more := pruneStale(got, 1, pruneSettled); more != 0 || len(again) != len(got) {
			t.Errorf("%s: pruned twice, %d more bytes", c.name, more)
		}
	}
}

// Az kazanç için geçmiş değiştirilmez; bağlam dolmak üzereyse değiştirilir.
func TestPruneWaitsForAWorthwhileGain(t *testing.T) {
	msgs := append(pruneStep("read_file", `{"path":"a"}`, strings.Repeat("x", 900)), pruneStep("read_file", `{"path":"a"}`, "x")...)
	if _, saved := pruneStale(msgs, pruneBatch, pruneSettled); saved != 0 {
		t.Errorf("saved %d bytes", saved)
	}
	if _, saved := pruneStale(msgs, 1, pruneSettled); saved == 0 {
		t.Error("nothing pruned near the limit")
	}
}

// Düzeltilen dosyanın eski metni sonraki isteklere girmez, bağlam bu yüzden
// dolmaz ve özet için model çağrılmaz.
func TestStaleOutputIsNotSentAgain(t *testing.T) {
	var log bytes.Buffer
	const big = 9000
	var replies []llm.Message
	for i := range 6 {
		f := fmt.Sprintf(`{"path":"%d.go"}`, i)
		replies = append(replies, toolCall("r", "read_file", f), toolCall("e", "edit_file", f))
	}
	p := &scriptedProvider{replies: append(replies, toolCall("t", "cmd", "go test ./..."), final("bitti"))}
	x := &checkTools{fakeTools: fakeTools{outputs: map[string]string{"read_file": strings.Repeat("x", big), "edit_file": "done"}}, results: []error{nil}}
	res, err := New(p, x, nil, Config{Approver: approveAll{}, ContextTokens: 16384, Audit: audit.New(&log)}).Run(context.Background(), "düzelt")
	if err != nil || res.Answer != "bitti" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	for n, call := range p.calls {
		full := 0
		for _, m := range call {
			if len(m.Content) > big {
				full++
			}
		}
		if full > 1 { // düzenlenen dosyanın metni yalnızca bir istek daha taşınır
			t.Errorf("call %d carries %d whole files", n+1, full)
		}
	}
	if s := log.String(); !strings.Contains(s, `"outcome":"pruned"`) || strings.Contains(s, `"outcome":"summary"`) {
		t.Errorf("audit:\n%s", s)
	}
}

// Bağlam sınırı aşılınca önce az kazançlı budama denenir; yeterse modelden
// özet istenmez. Sağlayıcının son saydığı isteğin boyu da ona göre düşer.
func TestPruningComesBeforeSummarizing(t *testing.T) {
	p := &scriptedProvider{} // özet istenirse hata döner
	e := New(p, &fakeTools{}, nil, Config{ContextTokens: 8192})
	// Dosya az önce düzenlendi; sınırda beklenmez.
	e.messages = append(pruneStep("read_file", `{"path":"a"}`, strings.Repeat("x", 1500)), pruneStep("edit_file", `{"path":"a"}`, "ok")...)
	before := len(e.messages[1].Content)
	e.lastPrompt, e.lastLen = e.compactor.Threshold()+100, len(e.messages)
	e.maybeCompact(context.Background(), 1, nil)
	removed := before - len(e.messages[1].Content)
	if len(p.calls) != 0 || len(e.messages) != 4 || removed < 1000 {
		t.Fatalf("model calls=%d messages=%d removed=%d bytes", len(p.calls), len(e.messages), removed)
	}
	if got, want := e.lastPrompt, e.compactor.Threshold()+100-removed/4; got != want {
		t.Errorf("last prompt = %d, want %d", got, want)
	}
}
