package engine

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/security"
	"github.com/syhgorath/agatha/internal/tools"
)

// Gerçek denemede qwen3:14b, testler düşerken sorgulanınca altı dosyayı okudu,
// isteği unuttu ve hiçbir şeyi düzeltmeden dosyaları özetleyip bitirdi.
func TestModelThatGivesUpIsPushed(t *testing.T) {
	test, edit, bad, read := toolCall("t", "cmd", "go test ./..."), toolCall("e", "edit_file", "ok"), toolCall("b", "edit_file", "bad"), toolCall("r", "read_file", "a.go")
	for _, c := range []struct {
		name    string
		cfg     Config
		results []error
		replies []llm.Message
		pushes  int
		warning bool
	}{
		{"goes on and finishes", Config{}, []error{errExit, nil}, []llm.Message{test, bad, final("özet"), read, final("özet"), edit, test, final("bitti")}, 1, false},
		{"gives up again", Config{}, []error{errExit}, []llm.Message{test, edit, final("özet"), final("özet"), final("olmadı")}, 1, true},
		{"only once per request", Config{}, []error{errExit, errExit}, []llm.Message{test, edit, final("1"), final("2"), test, final("3"), final("4")}, 1, true},
		// Başka bir denemede 8b ve 14b hiçbir dosyaya dokunmadan bıraktı:
		// biri düzeltmeyi yazıyla anlattı, öteki "değiştireyim mi?" diye sordu.
		{"nothing was tried", Config{}, []error{errExit, nil}, []llm.Message{test, final("şöyle düzeltin"), final("değiştireyim mi?"), read, edit, test, final("bitti")}, 1, false},
		{"a report is repeated once", Config{}, []error{errExit}, []llm.Message{test, final("düşüyor"), final("düşüyor"), final("düşüyor")}, 1, true},
		{"progress earns another push", Config{}, []error{errExit}, []llm.Message{test, final("1"), final("2"), edit, final("3"), final("4"), final("5")}, 2, true},
		{"at most three pushes", Config{}, []error{errExit}, []llm.Message{test, final("1"), final("2"), edit, final("3"), final("4"), edit, final("5"), final("6"), edit, final("7"), final("8")}, 3, true},
		{"a read-only session", Config{ReadOnly: true}, []error{errExit}, []llm.Message{test, final("düşüyor"), final("düşüyor")}, 0, true},
		{"a session that only reviews", Config{reportOnly: true}, []error{errExit}, []llm.Message{test, edit, final("düşüyor")}, 0, true},
		{"the user denied the edit", Config{Approver: &scriptedApprover{answers: [][]security.Verdict{{security.VerdictApprove}, {security.VerdictDeny}}}}, []error{errExit}, []llm.Message{test, edit, final("1"), final("2")}, 0, true},
		{"tests pass but files changed later", Config{}, []error{nil}, []llm.Message{test, edit, final("1"), final("2")}, 0, true},
		{"no step left for it", Config{MaxSteps: 4}, []error{errExit}, []llm.Message{test, edit, final("1"), final("2")}, 0, true},
	} {
		if c.cfg.Approver == nil {
			c.cfg.Approver = approveAll{}
		}
		p := &scriptedProvider{replies: c.replies}
		res, err := New(p, &checkTools{fakeTools: fakeTools{outputs: map[string]string{"edit_file": "done", "read_file": "x"}}, results: c.results}, nil, c.cfg).Run(context.Background(), "altı paketi düzelt")
		if err != nil || len(p.calls) != len(c.replies) {
			t.Errorf("%s: err=%v calls=%d", c.name, err, len(p.calls))
			continue
		}
		pushes := 0
		for i, m := range p.calls[len(p.calls)-1] {
			if m.Role == llm.RoleUser && i > 1 && (strings.HasSuffix(m.Content, msgGaveUp+"altı paketi düzelt") || strings.HasSuffix(m.Content, msgNothingFixed+"altı paketi düzelt")) {
				pushes++
			}
		}
		if pushes != c.pushes || (res.Warning != "") != c.warning {
			t.Errorf("%s: pushes=%d warning=%q", c.name, pushes, res.Warning)
		}
	}
}

// Yeni istekte hak yenilenir ve hatırlatma yeni isteği gösterir.
func TestGiveUpPushUsesTheLatestRequest(t *testing.T) {
	test, edit := toolCall("t", "cmd", "go test ./..."), toolCall("e", "edit_file", "ok")
	p := &scriptedProvider{replies: []llm.Message{test, edit, final("1"), final("2"), final("3"), edit, final("4"), final("5"), final("6"), final("7"), final("8")}}
	e := New(p, &checkTools{fakeTools: fakeTools{outputs: map[string]string{"edit_file": "done", "read_file": "x"}}, results: []error{errExit}}, nil, Config{Approver: approveAll{}})
	if _, err := e.Run(context.Background(), "ilk istek"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Continue(context.Background(), "ikinci istek"); err != nil {
		t.Fatal(err)
	}
	if m := lastMessage(p).Content; !strings.HasSuffix(m, msgGaveUp+"ikinci istek") {
		t.Fatalf("last message = %q", m)
	}
	// Düzenleme denenmeyen bir sonraki soru zorlanmaz.
	n := len(p.calls)
	if _, err := e.Continue(context.Background(), "ne kaldı?"); err != nil || strings.Contains(lastMessage(p).Content, msgGaveUp) {
		t.Fatalf("calls=%d err=%v last=%q", len(p.calls)-n, err, lastMessage(p).Content)
	}
}

// Testler düşerken bitirmeye kalkan küçük modelin işi, testler geçene kadar
// güçlü modele geçer: gerçek denemede qwen3:8b dört koşunun ikisinde hiç
// düzenleme denemeden bıraktı ve güçlü modele hiç sıra gelmedi.
func TestGivingUpAsksForTheStrongModel(t *testing.T) {
	test, bad := toolCall("t", "cmd", `"go test ./..."`), toolCall("e", "edit_file", `{"path":"a.txt","old_text":"yok","new_text":"yeni"}`)
	edit := toolCall("e", "edit_file", `{"path":"a.txt","old_text":"eski","new_text":"yeni"}`)
	for _, c := range []struct {
		name    string
		results []error
		first   []llm.Message // ilk istek
		next    []llm.Message // varsa ikinci istek
		want    []bool
	}{
		{"no edit tried", []error{errExit, nil}, []llm.Message{test, final("1"), test, final("bitti")}, nil, []bool{false, false, true, false}},
		{"only untested changes", nil, []llm.Message{edit, final("1"), final("2")}, nil, []bool{false, false, false}},
		{"asked in an earlier request", []error{errExit}, []llm.Message{test, final("1"), final("2"), final("2")}, []llm.Message{bad, final("3"), final("4")},
			[]bool{false, false, true, true, false, false, true}},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("eski\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		p := &signalProvider{scriptedProvider: scriptedProvider{replies: append(slices.Clone(c.first), c.next...)}}
		x := &editAndCheck{Executor: tools.NewWorkspaceRegistry(dir), checks: checkTools{results: c.results}}
		e := New(p, x, nil, Config{Approver: approveAll{}})
		if _, err := e.Run(context.Background(), "düzelt"); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if c.next != nil {
			if _, err := e.Continue(context.Background(), "devam"); err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
		}
		var got []bool
		for _, s := range p.got {
			got = append(got, s.Stuck)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: stuck = %v, want %v", c.name, got, c.want)
		}
	}
}
