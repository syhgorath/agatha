package planner

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func task(id, module string, deps ...string) string {
	return fmt.Sprintf(`{"id":%q,"module":%q,"title":"başlık %s","description":"açıklama %s","done_when":["test geçer"],"depends_on":["%s"],"changes_code":true}`,
		id, module, id, id, strings.Join(deps, `","`))
}

func parse(t *testing.T, tasks ...string) *Plan {
	t.Helper()
	p, err := Parse("istek", "Plan:\n```json\n"+`{"goal":"hedef","tasks":[`+strings.ReplaceAll(strings.Join(tasks, ","), `[""]`, `[]`)+"]}\n```")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// chain: t1 <- t2 <- t3, t4 bağımsız.
func chain(t *testing.T) *Plan {
	p := parse(t, task("t1", "api"), task("t2", "api", "t1"), task("t3", "web", "t2"), task("t4", "web"))
	if _, err := p.Approve(); err != nil {
		t.Fatal(err)
	}
	return p
}

func statuses(p *Plan) string {
	var out []string
	for _, n := range p.Leaves() {
		out = append(out, string(n.Status))
	}
	return strings.Join(out, " ")
}

func TestParseBuildsThreeLayers(t *testing.T) {
	p := parse(t, task("t1", "api"), task("t2", "web", "t1"), task("t3", "api"))
	var got []string
	for _, n := range p.Nodes {
		got = append(got, n.ID+"<"+n.Parent)
	}
	if want := []string{"root<", "m1<root", "m2<root", "t1<m1", "t2<m2", "t3<m1"}; !slices.Equal(got, want) {
		t.Fatalf("nodes = %v, want %v", got, want)
	}
	if statuses(p) != "DRAFT DRAFT DRAFT" || len(p.Ready()) != 0 {
		t.Fatal("an unapproved plan has runnable tasks")
	}
}

func TestParseRejects(t *testing.T) {
	long := strings.Repeat("uzun ", 3000)
	many := make([]string, MaxNodes)
	for i := range many {
		many[i] = task(fmt.Sprintf("t%d", i+1), "m")
	}
	for name, c := range map[string]struct{ json, want string }{
		"no json":     {"plan yok", "no JSON"},
		"bad json":    {`{"goal": }`, "not valid"},
		"no tasks":    {`{"goal":"x","tasks":[]}`, "tasks is empty"},
		"no goal":     {`{"goal":" ","tasks":[` + task("t1", "m") + `]}`, "goal is empty"},
		"long goal":   {`{"goal":"` + long + `","tasks":[` + task("t1", "m") + `]}`, "goal is too long"},
		"duplicate":   {`{"goal":"x","tasks":[` + task("t1", "m") + "," + task("t1", "m") + `]}`, "used twice"},
		"bad id":      {`{"goal":"x","tasks":[` + task("root2", "m") + `]}`, "not valid"},
		"unknown dep": {`{"goal":"x","tasks":[` + task("t1", "m", "t9") + `]}`, `"t9"`},
		"module dep":  {`{"goal":"x","tasks":[` + task("t1", "m", "m1") + `]}`, `"m1"`},
		"self":        {`{"goal":"x","tasks":[` + task("t1", "m", "t1") + `]}`, "cycle: t1"},
		"cycle":       {`{"goal":"x","tasks":[` + task("t1", "m") + "," + task("t2", "m", "t3") + "," + task("t3", "m", "t2") + `]}`, "cycle: t2, t3"},
		"too many":    {`{"goal":"x","tasks":[` + strings.Join(many, ",") + `]}`, "at most 50"},
		"long task":   {`{"goal":"x","tasks":[{"id":"t1","title":"a","description":"` + long + `","changes_code":true}]}`, "split it"},
		"no desc":     {`{"goal":"x","tasks":[{"id":"t1","title":"a","changes_code":true}]}`, "needs a title"},
		"no role":     {`{"goal":"x","tasks":[{"id":"t1","title":"a","description":"b"}]}`, "use one of architect"},
	} {
		if _, err := Parse("istek", strings.ReplaceAll(c.json, `[""]`, `[]`)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
	}
}

func TestReadyFollowsDependencies(t *testing.T) {
	p := chain(t)
	if ids(p.Ready()) != "t1, t4" || !slices.Equal(p.Waiting(p.Node("t3")), []string{"t2"}) {
		t.Fatalf("ready = %s", ids(p.Ready()))
	}
	p.Complete(p.Node("t1"), []string{"x"}, nil, "")
	p.Node("t4").Status = Failed
	if ids(p.Ready()) != "t2" {
		t.Fatalf("ready = %s", ids(p.Ready()))
	}
}

func TestEditRipple(t *testing.T) {
	// Görev: kendisi DRAFT, doğrudan bağımlısı STALE, dolaylısı kullanıcıya sorulur.
	p := chain(t)
	indirect, err := p.Edit("t1", "yeni", false)
	if err != nil || statuses(p) != "DRAFT STALE LOCKED LOCKED" || ids(indirect) != "t3" {
		t.Fatalf("statuses=%s indirect=%s err=%v", statuses(p), ids(indirect), err)
	}
	if p.Node("t2").Note != "t1 değişti" || len(p.Ready()) != 1 {
		t.Fatalf("note=%q ready=%s", p.Node("t2").Note, ids(p.Ready()))
	}
	p = chain(t)
	if indirect, _ := p.Edit("t1", "yeni", true); statuses(p) != "DRAFT STALE STALE LOCKED" || len(indirect) != 0 {
		t.Fatalf("deep: %s", statuses(p))
	}
	// Modül: kendi görevleri doğrudan, onlara bağlı olanlar dolaylı etkilenir.
	p = chain(t)
	if indirect, _ := p.Edit("m1", "gin kullan", false); statuses(p) != "STALE STALE LOCKED LOCKED" || ids(indirect) != "t3" {
		t.Fatalf("module: %s, indirect %s", statuses(p), ids(indirect))
	}
	// Kök her dilimdedir. DRAFT zaten onay bekler, STALE'e dönmez.
	p = chain(t)
	p.Node("t4").Status = Draft
	if p.Edit("root", "yeni hedef", false); statuses(p) != "STALE STALE STALE DRAFT" {
		t.Fatalf("root: %s", statuses(p))
	}
	// Geçersiz düzenleme hiçbir şeyi değiştirmez.
	p = chain(t)
	for _, id := range []string{"root", "m1", "t1"} {
		if _, err := p.Edit(id, strings.Repeat("uzun ", 3000), false); err == nil || strings.HasPrefix(p.Node(id).Description, "uzun") || statuses(p) != "LOCKED LOCKED LOCKED LOCKED" {
			t.Fatalf("%s: err=%v statuses=%s", id, err, statuses(p))
		}
	}
}

func TestApproveRemoveRequeue(t *testing.T) {
	p := chain(t)
	p.Edit("t1", "yeni", false)
	if _, err := p.Approve("t9"); err == nil {
		t.Fatal("unknown id approved")
	}
	if got, _ := p.Approve("t2"); ids(got) != "t2" || statuses(p) != "DRAFT LOCKED LOCKED LOCKED" {
		t.Fatalf("approved %s: %s", ids(got), statuses(p))
	}
	if err := p.Remove("t1"); err == nil || !strings.Contains(err.Error(), "t2") {
		t.Fatalf("a task with dependents was removed: %v", err)
	}
	if err := p.Remove("t3"); err != nil || p.Node("t3") != nil {
		t.Fatal(err)
	}
	p.Node("t2").Status, p.Node("t4").Status = Building, Failed
	if p.Requeue(false); statuses(p) != "DRAFT LOCKED FAILED" {
		t.Fatal(statuses(p))
	}
	if p.Requeue(true); statuses(p) != "DRAFT LOCKED LOCKED" {
		t.Fatal(statuses(p))
	}
}

func TestCompleteMarksDoneConsumersStaleOnlyWhenTheResultChanged(t *testing.T) {
	p := chain(t)
	for _, id := range []string{"t1", "t2"} {
		if stale := p.Complete(p.Node(id), []string{id}, nil, ""); len(stale) != 0 {
			t.Fatalf("first run marked %s stale", ids(stale))
		}
	}
	if stale := p.Complete(p.Node("t1"), []string{"t1"}, nil, ""); len(stale) != 0 {
		t.Fatal("same result made a consumer stale")
	}
	if stale := p.Complete(p.Node("t1"), []string{"başka"}, nil, ""); ids(stale) != "t2" || statuses(p) != "DONE STALE LOCKED LOCKED" {
		t.Fatalf("stale = %s: %s", ids(stale), statuses(p))
	}
}

func TestSliceHasOnlyDirectContext(t *testing.T) {
	p := chain(t)
	p.Edit("m2", "yalnızca React", false)
	p.Complete(p.Node("t1"), []string{"UZAK"}, nil, "")
	p.Complete(p.Node("t2"), []string{"kısa", "ayrıntı"}, []string{"api.go"}, "")
	s, err := p.Slice("t3")
	if err != nil || s.Goal != "hedef" || !strings.Contains(s.Task, "açıklama t3") || !strings.Contains(s.Task, "- test geçer") {
		t.Fatalf("slice = %+v, %v", s, err)
	}
	if want := "web: yalnızca React\nt2 (başlık t2) by backend, code:\n- kısa\n- ayrıntı\n- files: api.go\n"; s.Results != want {
		t.Fatalf("results = %q, want %q", s.Results, want)
	}
	if all := s.Goal + s.Results + s.Task; strings.Contains(all, "UZAK") || strings.Contains(all, "t4") {
		t.Fatalf("unrelated nodes in the slice: %q", all)
	}
	// Yeniden yapılan görev kendi eski sonucunu görür.
	if s, _ := p.Slice("t2"); !strings.Contains(s.Task, "already done once") || !strings.Contains(s.Task, "ayrıntı") {
		t.Fatalf("task = %q", s.Task)
	}
}

func TestSliceShortensResultsStepByStep(t *testing.T) {
	p := chain(t)
	set := func(first, rest, file string) string {
		p.Node("t2").Result, p.Node("t2").Files = []string{first, rest}, []string{file}
		s, err := p.Slice("t3")
		if tokens(s.Results) > ring2Max != (err != nil) {
			t.Fatalf("%d tokens, err %v", tokens(s.Results), err)
		}
		if err != nil && !errors.Is(err, ErrTooManyResults) {
			t.Fatal(err)
		}
		return s.Results
	}
	long := strings.Repeat("uzun ", 2000)
	if r := set("ilk", long, "a.go"); !strings.Contains(r, "- ilk") || strings.Contains(r, "uzun") {
		t.Fatalf("results = %.80q", r)
	}
	if r := set(long, "x", "a.go"); strings.Contains(r, "uzun") || !strings.Contains(r, "a.go") {
		t.Fatalf("results = %.80q", r)
	}
	if set("ilk", "x", long); p.Node("t3").Status != Locked {
		t.Fatal("Slice changed the plan")
	}
}
