package planner

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// team, rolleri verilen onaylı bir plandır: "t1 architect", "t2 backend t1" …
func team(t *testing.T, specs ...string) *Plan {
	t.Helper()
	p := &Plan{Request: "istek", Nodes: []*Node{{ID: "root", Kind: Root, Description: "hedef"}, {ID: "m1", Parent: "root", Kind: Branch, Title: "m"}}}
	for _, s := range specs {
		f := strings.Fields(s)
		r := Role(f[1])
		p.Nodes = append(p.Nodes, &Node{ID: f[0], Parent: "m1", Kind: Leaf, Title: f[0], Description: "iş", Role: r, Writes: r.Writes(), DependsOn: f[2:], Status: Locked})
	}
	if err := p.validate(); err != nil {
		t.Fatal(err)
	}
	return p
}

// finish, görevleri sonucuyla bitirir; dosya değiştirenler kendi adlı dosyayı yazar.
func (p *Plan) finish(ids ...string) {
	for _, id := range ids {
		n := p.Node(id)
		var files []string
		if n.Writes {
			files = []string{id + ".go"}
		}
		p.Complete(n, []string{id + " sonucu"}, files, "")
	}
}

func TestParseRoles(t *testing.T) {
	for in, want := range map[string]Role{
		`"role":"reviewer"`: Reviewer, `"role":" DevOps "`: DevOps, `"role":"coder"`: Backend,
		`"changes_code":true`: Backend, `"changes_code":false`: Researcher, `"role":"writer","changes_code":false`: Writer,
		`"role":"orchestrator"`: "", `"role":"müdür","changes_code":true`: "",
	} {
		p, err := Parse("x", `{"goal":"h","tasks":[{"id":"t1","title":"a","description":"b",`+in+`}]}`)
		switch {
		case want == "" && err == nil:
			t.Errorf("%s was accepted", in)
		case want != "" && (err != nil || p.Node("t1").Role != want || p.Node("t1").Writes != want.Writes()):
			t.Errorf("%s: %+v, %v", in, p, err)
		}
	}
	if _, err := Parse("x", `{"goal":"h","tasks":[{"id":"t1","title":"a","description":"b","role":"writer"},{"id":"t2","title":"a","description":"b","role":"backend","depends_on":["t1"]}]}`); err == nil {
		t.Error("a task may not depend on a writer")
	}
}

func TestSetRole(t *testing.T) {
	p := team(t, "t1 backend", "t2 backend t1")
	p.finish("t1")
	if err := p.SetRole("t1", "architect"); err != nil || p.Node("t1").Role != Architect || p.Node("t1").Status != Draft {
		t.Fatalf("%+v %v", p.Node("t1"), err)
	}
	if err := p.SetRole("t1", "writer"); err == nil || p.Node("t1").Role != Architect {
		t.Fatal("an invalid role change was kept")
	}
	if p.SetRole("t1", "") == nil || p.SetRole("m1", "backend") == nil {
		t.Fatal("bad role change accepted")
	}
}

func TestWriterWaitsForEveryone(t *testing.T) {
	p := team(t, "t1 writer", "t2 backend", "t3 writer")
	if ids(p.Ready()) != "t2" || !slices.Equal(p.Waiting(p.Node("t1")), []string{"t2"}) {
		t.Fatalf("ready = %s", ids(p.Ready()))
	}
	p.finish("t2")
	if ids(p.Ready()) != "t1, t3" {
		t.Fatalf("ready = %s", ids(p.Ready()))
	}
}

func TestRejectSendsWorkBack(t *testing.T) {
	p := team(t, "t1 backend", "t2 frontend", "t3 devops t1 t2", "t4 reviewer t3", "t5 researcher t1")
	p.finish("t1", "t2", "t3", "t5")
	gate := p.Node("t4")
	gate.Status = Building
	// Yalnızca bulgunun andığı görev; aradaki test de yeniden çalışır.
	again, err := p.Reject(gate, []string{"uzun/t1.go:3 taşma", "yeniden test et"})
	if err != nil || ids(again) != "t1, t3, t4" || statuses(p) != "LOCKED DONE LOCKED LOCKED DONE" {
		t.Fatalf("%s %s %v", ids(again), statuses(p), err)
	}
	if ids(p.Ready()) != "t1" || !strings.Contains(p.Node("t1").Note, "düzeltme 1/2: t4") {
		t.Fatalf("ready %s, %+v", ids(p.Ready()), p.Node("t1"))
	}
	s, _ := p.Slice("t1")
	if !strings.Contains(s.Feedback, "- uzun/t1.go:3 taşma\n") || !strings.Contains(s.Task, "checked and rejected") || strings.Contains(s.Task, "taşma") {
		t.Fatalf("slice = %+v", s)
	}
	// Eski sonucu kullanan bir görev çalışırken düzeltme başlamaz.
	p.Node("t5").Status = Building
	if len(p.Ready()) != 0 {
		t.Fatal("rework started under a running consumer")
	}
	p.Node("t5").Status = Done
	if stale := p.Complete(p.Node("t1"), []string{"düzeltildi"}, []string{"ek.go"}, ""); ids(stale) != "t5" {
		t.Fatalf("stale = %s", ids(stale))
	}
	if n := p.Node("t1"); !slices.Equal(n.Files, []string{"ek.go", "t1.go"}) || n.Feedback != nil {
		t.Fatalf("%+v", n)
	}
	if s, _ := p.Slice("t4"); !strings.Contains(s.Feedback, "taşma") {
		t.Fatal("the reviewer does not know what it rejected")
	}
	// Bulgular kimseyi anmıyorsa hepsi döner; ikinci turdan sonra karar kullanıcının.
	p.finish("t3")
	if again, _ := p.Reject(gate, []string{"genel sorun"}); ids(again) != "t1, t2, t3, t4" {
		t.Fatalf("again = %s", ids(again))
	}
	p.finish("t1", "t2", "t3")
	if again, err := p.Reject(gate, []string{"yine"}); !errors.Is(err, ErrRejected) || again != nil || p.Node("t1").Status != Done {
		t.Fatalf("%s %v", ids(again), err)
	}
	gate.Status = Failed
	if p.Requeue(true); gate.Rejections != 0 || gate.Status != Locked {
		t.Fatalf("%+v", gate)
	}
}

// Planda yapılmamış bir işi inceleyen görevin reddi, kimseye geri dönmez.
func TestRejectWithoutAuthor(t *testing.T) {
	p := team(t, "t1 researcher", "t2 reviewer t1", "t3 backend t2")
	p.finish("t1")
	if again, err := p.Reject(p.Node("t2"), []string{"t3.go hatalı"}); again != nil || err != nil {
		t.Fatalf("%v %v", again, err)
	}
}

// Gerçek denemede görüldü: bulgular geçen bir testi de andı ve hata, dosyası
// bilinmeyen (elle bitmiş sayılan) görevde olduğu halde yalnızca öteki döndü.
func TestRejectKeepsAuthorsWithUnknownFiles(t *testing.T) {
	p := team(t, "t1 backend", "t2 backend", "t3 backend", "t4 devops t1 t2 t3")
	p.finish("t1", "t3")
	p.Node("t2").Status = Done
	if again, _ := p.Reject(p.Node("t4"), []string{"fiyat/fiyat_test.go:7 düştü", "t1.go ok"}); ids(again) != "t1, t2, t4" {
		t.Fatalf("again = %s", ids(again))
	}
	// Bulgular kimseyi anmıyorsa yalnızca bilinmeyen değil, hepsi döner.
	p.finish("t1", "t3")
	p.Node("t2").Status = Done
	if again, _ := p.Reject(p.Node("t4"), []string{"genel sorun"}); ids(again) != "t1, t2, t3, t4" {
		t.Fatalf("again = %s", ids(again))
	}
}

func TestMentions(t *testing.T) {
	for text, want := range map[string]bool{"t1 bozuk": true, "(t1)": true, "t10 bozuk": false, "at1": false, "web/t1": false} {
		if mentions(text, "t1") != want {
			t.Errorf("mentions(%q) != %v", text, want)
		}
	}
}

func TestMentionsFile(t *testing.T) {
	for _, c := range []struct {
		text, file string
		want       bool
	}{
		{"uzun/fiyat/fiyat_test.go (line 7): 190, want 180", "fiyat/fiyat.go", true}, {"FAIL uzun/fiyat 0.2s", "fiyat/fiyat.go", true},
		{"uzun/fiyat2/x.go", "fiyat/fiyat.go", false}, {"main.go:3 hata", "main.go", true}, {"main_test.go:3", "main.go", false},
	} {
		if mentionsFile(c.text, c.file) != c.want {
			t.Errorf("mentionsFile(%q, %q) != %v", c.text, c.file, c.want)
		}
	}
}

func TestTestedTogether(t *testing.T) {
	p := team(t, "t1 backend", "t2 frontend", "t3 devops t1 t2", "t4 writer")
	p.finish("t1", "t2")
	check := func(want bool, why string) {
		t.Helper()
		if p.TestedTogether() != want {
			t.Errorf("%s: %v", why, !want)
		}
	}
	check(false, "not tested yet")
	p.Complete(p.Node("t3"), []string{Approved}, nil, "no test was run")
	check(false, "only a build")
	p.Complete(p.Node("t3"), []string{Approved}, nil, "")
	p.finish("t4")
	check(true, "tested")
	p.Node("t3").DependsOn = []string{"t1"}
	check(false, "t2 was not part of the test")
}

func TestFinalTestsCoverAllCode(t *testing.T) {
	task := func(id, role, deps string) string {
		return `{"id":"` + id + `","title":"a","description":"b","role":"` + role + `","depends_on":[` + deps + `]}`
	}
	for _, c := range []struct{ tasks, id, want string }{
		{task("t1", "backend", "") + "," + task("t2", "frontend", "") + "," + task("t3", "devops", `"t2"`) + "," + task("t4", "writer", ""), "t3", "[t2 t1]"},
		{task("t1", "backend", "") + "," + task("t2", "reviewer", `"t1"`) + "," + task("t3", "devops", `"t2"`), "t3", "[t2]"}, // dolaylı bağ yeter
		{task("t1", "devops", "") + "," + task("t2", "backend", `"t1"`) + "," + task("t3", "backend", ""), "t1", "[]"},        // önce test, sonra kod
	} {
		p, err := Parse("x", `{"goal":"h","tasks":[`+c.tasks+`]}`)
		if err != nil || fmt.Sprint(p.Node(c.id).DependsOn) != c.want {
			t.Errorf("%s: %v %v, want %s", c.tasks, p.Node(c.id).DependsOn, err, c.want)
		}
	}
}

func TestNeedsCombinedTest(t *testing.T) {
	p := team(t, "t1 backend", "t2 backend", "t3 writer", "t4 devops t1 t2")
	p.finish("t1", "t3")
	if p.NeedsCombinedTest() {
		t.Error("one code task and its documentation need no combined test")
	}
	p.finish("t2")
	if !p.NeedsCombinedTest() {
		t.Error("two code tasks were not tested together")
	}
	p.Complete(p.Node("t4"), []string{Approved}, nil, "")
	if p.NeedsCombinedTest() {
		t.Error("they were tested together")
	}
}

func TestContractsAndCard(t *testing.T) {
	p := team(t, "t1 architect", "t2 backend t1")
	p.finish("t1")
	if fmt.Sprint(p.Contracts()) != "[t1.go]" {
		t.Fatal(p.Contracts())
	}
	if s, _ := p.Slice("t2"); !strings.Contains(s.Results, "t1 (t1) by architect, contract:\n- This contract is locked") {
		t.Fatalf("%q", s.Results)
	}
	c, err := p.Card("p1", "t2")
	raw, _ := json.Marshal(c)
	if err != nil || c.ID != "p1-t2" || c.FromRole != "orchestrator" || c.ToRole != Backend || len(c.Inputs) != 1 ||
		!strings.Contains(string(raw), `"kind":"contract"`) || c.Inputs[0].Files[0] != "t1.go" {
		t.Fatalf("%s %v", raw, err)
	}
	if _, err := p.Card("p1", "m1"); err == nil {
		t.Fatal("a module has no card")
	}
}
