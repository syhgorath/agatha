package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/planner"
	"github.com/syhgorath/agatha/internal/security"
	"github.com/syhgorath/agatha/internal/tools"
)

func roleNode(id string, r planner.Role, deps ...string) *planner.Node {
	n := leafNode(id, r.Writes(), deps...)
	n.Role = r
	return n
}

func write(path, text string) llm.Message {
	return toolCall("w", "edit_file", `{"path":"`+path+`","old_text":"","new_text":"`+text+`"}`)
}

func sh(command string) llm.Message {
	return toolCall("s", "bash_exec", `{"command":"`+command+`"}`)
}

var readA = toolCall("r", "read_file", `{"path":"a.txt"}`)

func TestVerdict(t *testing.T) {
	for answer, want := range map[string]string{
		"VERDICT: APPROVED":                              planner.Approved,
		"**VERDICT: REJECTED**\n- a.go:1 hata":           planner.Rejected,
		"- Verdict: rejected\n- a.go:1 hata":             planner.Rejected,
		"VERDICT: REJECTED":                              "",
		"hepsi iyi":                                      "",
		"VERDICT: APPROVED\nVERDICT: REJECTED\n- a hata": "",
		"I would say the VERDICT: APPROVED is right":     "",
	} {
		got, items, problem := verdict(answer)
		if got != want || (problem == "") != (want != "") {
			t.Errorf("verdict(%q) = %q, %q", answer, got, problem)
		}
		if want == planner.Rejected && !slices.Equal(items, []string{"a.go:1 hata"}) {
			t.Errorf("items = %q", items)
		}
	}
}

func TestRoleFileScope(t *testing.T) {
	for _, c := range []struct {
		role planner.Role
		file string
		ok   bool
	}{
		{planner.Architect, "docs/api.md", true}, {planner.Architect, "docs/schemas/a.json", true}, {planner.Architect, "api.proto", true},
		{planner.Architect, "package.json", false}, {planner.Architect, ".github/workflows/ci.yml", false}, {planner.Architect, "main.go", false}, {planner.Architect, "docs/x.js", false},
		{planner.Writer, "README.md", true}, {planner.Writer, "docs/a.json", false}, {planner.Writer, "SOZLESME.md", false},
		{planner.Backend, "main.go", true}, {planner.Backend, "sozlesme.md", false}, {planner.Architect, "sozlesme.md", true}, {"", "sozlesme.md", false},
	} {
		if why := outOfScope(c.role, []string{"sozlesme.md"}, []string{c.file}); (why == "") != c.ok {
			t.Errorf("%s %s: %q", c.role, c.file, why)
		}
	}
}

// Rolün araçları yalnızca gizlenmez: model yine de çağırırsa engellenir.
func TestRolePermissionsAreEnforced(t *testing.T) {
	p := planOf(roleNode("t1", planner.Architect), roleNode("t2", planner.Backend, "t1"), roleNode("t3", planner.Writer))
	var asked int
	ap := ctxApprover(func(_ context.Context, r []security.ApprovalRequest) ([]security.Response, error) {
		asked++
		return security.All(len(r), security.VerdictApprove), nil
	})
	s, tp, err := runPlan(t, ap, nil, p, map[string][]llm.Message{
		"T1": {sh("touch kacak"), write("main.go", "package x"), write("docs/api.md", "sözleşme"), final("- sözleşme yazıldı")},
		"T2": {toolCall("e", "edit_file", `{"path":"docs/api.md","old_text":"sözleşme","new_text":"başka"}`), write("main.go", "package kod"), final("- kod"), final("- test yok")},
		"T3": {readA, write("main.md", "belge"), final("- belge")},
	}, nil)
	if err != nil || planStatuses(p) != "t1=DONE t2=DONE t3=DONE" {
		t.Fatalf("%s err=%v notes=%q %q %q", planStatuses(p), err, p.Node("t1").Note, p.Node("t2").Note, p.Node("t3").Note)
	}
	read := func(name string) string {
		b, _ := os.ReadFile(filepath.Join(s.dir, name))
		return string(b)
	}
	if read("docs/api.md") != "sözleşme" || read("main.go") != "package kod" || read("kacak") != "" {
		t.Fatalf("api=%q main=%q kacak=%q", read("docs/api.md"), read("main.go"), read("kacak"))
	}
	if asked != 3 { // yalnızca üç değişikliğin uygulanması
		t.Errorf("%d approval cards", asked)
	}
	if out := lastTool(tp.calls["T1"][1]); !strings.Contains(out, "architect role has no bash_exec") {
		t.Errorf("architect shell: %q", out)
	}
	if out := lastTool(tp.calls["T1"][2]); !strings.Contains(out, "may only change") {
		t.Errorf("architect code: %q", out)
	}
	if out := lastTool(tp.calls["T2"][1]); !strings.Contains(out, "locked contract") {
		t.Errorf("backend contract: %q", out)
	}
	if n := p.Node("t1").Note + p.Node("t3").Note; n != "" { // komutu olmayan rolden test beklenmez
		t.Errorf("notes = %q", n)
	}
	if sys := tp.calls["T3"][0][0].Content; !strings.Contains(sys, "technical writer") {
		t.Errorf("system prompt = %q", sys)
	}
}

// edit_file'ı atlayıp kabukla değiştirilen sözleşme de reddedilir.
func TestLockedContractSurvivesTheShell(t *testing.T) {
	arch := roleNode("t1", planner.Architect)
	arch.Status, arch.Files, arch.Result = planner.Done, []string{"a.txt"}, []string{"sözleşme"}
	p := planOf(arch, roleNode("t2", planner.Backend, "t1"))
	s, _, err := runPlan(t, approveAll{}, nil, p, map[string][]llm.Message{"T2": {sh("echo x > a.txt"), final("- yaptım"), final("- yaptım")}}, nil)
	if err != nil || planStatuses(p) != "t1=DONE t2=FAILED" || s.a(t) != "eski\n" || !strings.Contains(p.Node("t2").Note, "locked contract") {
		t.Fatalf("%s a=%q note=%q err=%v", planStatuses(p), s.a(t), p.Node("t2").Note, err)
	}
}

func TestReviewerSendsWorkBackUntilItIsRight(t *testing.T) {
	p := planOf(roleNode("t1", planner.Backend), roleNode("t2", planner.Reviewer, "t1"))
	edit := func(from, to string) llm.Message {
		return toolCall("e", "edit_file", `{"path":"a.txt","old_text":"`+from+`","new_text":"`+to+`"}`)
	}
	s, tp, err := runPlan(t, approveAll{}, nil, p, map[string][]llm.Message{
		"T1": {edit("eski", "yanlış"), final("- v1"), final("- v1"), edit("yanlış", "doğru"), final("- v2"), final("- v2")},
		"T2": {readA, final("bence kötü"), final(planner.Rejected + "\n- a.txt:1 yanlış, doğru olmalı"), readA, final(planner.Approved + "\n- düzelmiş")},
	}, nil)
	if err != nil || planStatuses(p) != "t1=DONE t2=DONE" || s.a(t) != "doğru\n" {
		t.Fatalf("%s a=%q err=%v", planStatuses(p), s.a(t), err)
	}
	again := tp.calls["T1"][3]
	if m := again[1].Content; !strings.HasPrefix(m, "T1") {
		t.Fatalf("task = %q", m)
	}
	if n := p.Node("t2"); !slices.Equal(n.Result, []string{planner.Approved, "düzelmiş"}) || n.Rejections != 0 {
		t.Fatalf("%+v", n)
	}
	for _, m := range tp.calls["T2"][0] {
		if strings.Contains(m.Content, "edit_file runs immediately") {
			t.Error("the reviewer got the writer's prompt")
		}
	}
}

func TestLeafTaskCarriesTheFindings(t *testing.T) {
	sl := planner.Slice{Task: "iş", Goal: "h", Feedback: "- a.txt:1 bozuk\n"}
	builder, gate := leafTask(roleNode("t1", planner.Backend), sl), leafTask(roleNode("t2", planner.Reviewer), sl)
	want := WrapUntrusted("review", sl.Feedback)
	if !strings.Contains(builder, "Another agent fixes the others:\n"+want) || !strings.Contains(gate, "You rejected an earlier version") || !strings.Contains(gate, want) {
		t.Fatalf("%q\n%q", builder, gate)
	}
}

// Yazar, anlattığı projeden bir şey okumadan belge yazamaz (gerçek modelde görüldü).
func TestWriterMustReadFirst(t *testing.T) {
	p := planOf(roleNode("t1", planner.Writer))
	s, tp, err := runPlan(t, approveAll{}, nil, p, map[string][]llm.Message{
		"T1": {write("README.md", "uydurma"), write("README.md", "yine"), readA, write("README.md", "gerçek"), final("- belge")},
	}, nil)
	got, _ := os.ReadFile(filepath.Join(s.dir, "README.md"))
	if err != nil || planStatuses(p) != "t1=DONE" || string(got) != "gerçek" {
		t.Fatalf("%s %q note=%q err=%v", planStatuses(p), got, p.Node("t1").Note, err)
	}
	for _, call := range tp.calls["T1"][1:3] {
		// Ret, okunacak dosyayı adıyla söyler; "dosyayı yeniden oku" notu yanıltırdı.
		if out := lastTool(call); !strings.Contains(out, "one of these: a.txt") || strings.Contains(out, "failed edit number") {
			t.Errorf("write without reading: %q", out)
		}
	}
}

func TestUnreadProject(t *testing.T) {
	for _, c := range []struct {
		files, read []string
		want        string
	}{
		{[]string{".gitignore", "a.go", "docs/b.md", "README.md"}, nil, "[a.go]"}, // önce kaynak
		{[]string{"a.go", "README.md"}, []string{"readme.md"}, "[a.go]"},          // yalnızca yazacağı belgeyi okudu
		{[]string{"a.go", "README.md"}, []string{"a.go"}, "[]"},
		{[]string{"docs/b.md", "README.md", "(the list is not complete)"}, nil, "[docs/b.md]"},
		{[]string{"1.go", "2.go", "3.go", "4.go", "5.go", "6.go"}, nil, "[1.go 2.go 3.go 4.go 5.go]"},
		{[]string{"README.md"}, nil, "[]"}, {nil, nil, "[]"}, // okunacak başka dosya yok
	} {
		if got := fmt.Sprint(unreadProject(c.files, &recordingTools{files: c.read})("README.md")); got != c.want {
			t.Errorf("%v read %v: %v", c.files, c.read, got)
		}
	}
}

// Reddedilen işte görevin payı yoksa, test çalıştırıp hiçbir şeyi değiştirmeyen
// ajan başarısız sayılmaz (gerçek modelde görüldü).
func TestReworkMayChangeNothing(t *testing.T) {
	p := planOf(roleNode("t1", planner.Backend), roleNode("t2", planner.Reviewer, "t1"))
	_, tp, err := runPlan(t, approveAll{}, nil, p, map[string][]llm.Message{
		"T1": {toolCall("e", "edit_file", `{"path":"a.txt","old_text":"eski","new_text":"yeni"}`), final("- v1"), final("- v1"),
			sh("go test ./yok"), final("- sorun bende değil"), final("- sorun bende değil"), final("- sorun bende değil"), final("- sorun bende değil")},
		"T2": {readA, final(planner.Rejected + "\n- başka bir yer bozuk"), readA, final(planner.Approved)},
	}, nil)
	if err != nil || planStatuses(p) != "t1=DONE t2=DONE" || !slices.Equal(p.Node("t1").Files, []string{"a.txt"}) {
		t.Fatalf("%s note=%q files=%v err=%v", planStatuses(p), p.Node("t1").Note, p.Node("t1").Files, err)
	}
	last := tp.calls["T1"][len(tp.calls["T1"])-1]
	if !slices.ContainsFunc(last, func(m llm.Message) bool { return strings.Contains(m.Content, "you have not opened any file") }) {
		t.Error("the sub-agent was not told to read the files")
	}
}

// Hiç çalışmamış bir komut, testlerin çalıştığına kanıt değildir.
func TestOnlyRealCommandsCount(t *testing.T) {
	for _, c := range []struct {
		out  string
		err  error
		want int
	}{{"exit_code: 0", nil, 1}, {"exit_code: 1", errors.New("command exited with code 1"), 1}, {"", errors.New("PERMISSION_DENIED"), 0}} {
		r := &recordingTools{Executor: stubExecutor{out: c.out, err: c.err}}
		r.Execute(context.Background(), shellToolName, `{"command":"go test ./..."}`)
		if r.commands != c.want {
			t.Errorf("%q %v: %d commands", c.out, c.err, r.commands)
		}
	}
}

type stubExecutor struct {
	Executor
	out string
	err error
}

func (s stubExecutor) Execute(context.Context, string, string) (string, error) { return s.out, s.err }

// Düzeltme turları bitince karar kullanıcıya kalır; sonsuz döngü olmaz.
func TestRejectionIsLimited(t *testing.T) {
	p := planOf(roleNode("t1", planner.Backend), roleNode("t2", planner.Reviewer, "t1"), roleNode("t3", planner.Backend, "t2"))
	var t1, t2 []llm.Message
	for i, w := range []string{"eski", "a1", "a2", "a3"}[:3] {
		t1 = append(t1, toolCall("e", "edit_file", `{"path":"a.txt","old_text":"`+w+`","new_text":"`+[]string{"a1", "a2", "a3"}[i]+`"}`), final("- "+w), final("- "+w))
		t2 = append(t2, readA, final(planner.Rejected+"\n- hâlâ bozuk"))
	}
	_, _, err := runPlan(t, approveAll{}, nil, p, map[string][]llm.Message{"T1": t1, "T2": t2}, nil)
	n := p.Node("t2")
	if err != nil || planStatuses(p) != "t1=DONE t2=FAILED t3=LOCKED" || !strings.Contains(n.Note, "düzeltme turları bitti") || !slices.Equal(n.Result, []string{planner.Rejected, "hâlâ bozuk"}) {
		t.Fatalf("%s %+v err=%v", planStatuses(p), n, err)
	}
}

// Testleri çalıştıran rolde son söz çıkış kodunundur ve hiçbir dosya kalmaz.
func TestDevOps(t *testing.T) {
	run := func(replies ...llm.Message) (*writeSession, *planner.Plan, *taskProvider) {
		p := planOf(roleNode("t1", planner.DevOps))
		s, tp, err := runPlan(t, approveAll{}, nil, p, map[string][]llm.Message{"T1": replies}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(s.dir, "cikti")); err == nil {
			t.Error("a file of the test runner reached the workspace")
		}
		return s, p, tp
	}
	// "go test ./yok" her zaman düşer; model geçti dese de sonuç redtir.
	_, p, tp := run(sh("go test ./yok"), final(planner.Approved+"\n- geçti"))
	if n := p.Node("t1"); n.Status != planner.Done || n.Result[0] != planner.Rejected || !strings.Contains(n.Result[1], "go test ./yok") {
		t.Fatalf("%+v", n)
	}
	if sys := tp.calls["T1"][0][0].Content; !strings.Contains(sys, "build and test runner") {
		t.Errorf("system prompt = %q", sys)
	}
	var offered []string
	for _, d := range (scopedTools{Executor: tools.NewWorkspaceRegistry(t.TempDir()), role: planner.DevOps}).Definitions() {
		offered = append(offered, d.Function.Name)
	}
	if slices.Contains(offered, "edit_file") || !slices.Contains(offered, "read_file") {
		t.Errorf("devops tools = %v", offered)
	}
	_, p, _ = run(sh("touch cikti"), write("b.go", "package x"), final(planner.Approved+"\n- derlendi"))
	if n := p.Node("t1"); n.Status != planner.Done || n.Result[0] != planner.Approved || !strings.Contains(n.Note, "no test was run") {
		t.Fatalf("%+v", n)
	}
	_, p, _ = run(final(planner.Approved), final(planner.Approved), final(planner.Approved))
	if n := p.Node("t1"); n.Status != planner.Failed || !strings.Contains(n.Note, "ran no command") {
		t.Fatalf("%+v", n)
	}
}
