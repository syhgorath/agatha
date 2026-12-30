package planner

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
)

// Role, bir görevi yapacak uzmandır (docs/specs/product-behavior-and-eval-plan.md,
// bölüm 2). Müdür burada yoktur: planı yazan model ve planı yürüten motordur.
// Yetkileri internal/engine/roles.go uygular.
type Role string

const (
	Architect  Role = "architect"
	Researcher Role = "researcher"
	Backend    Role = "backend"
	Frontend   Role = "frontend"
	Reviewer   Role = "reviewer"
	DevOps     Role = "devops"
	Writer     Role = "writer"
)

// Roles, bir göreve verilebilen rollerdir.
var Roles = []Role{Architect, Researcher, Backend, Frontend, Reviewer, DevOps, Writer}

// Writes, rolün sonucunun dosya değişikliği olduğunu söyler.
func (r Role) Writes() bool {
	return r == Architect || r == Backend || r == Frontend || r == Writer
}

// Gate, rolün başka görevlerin sonucunu onaylayıp reddettiğini söyler.
func (r Role) Gate() bool { return r == Reviewer || r == DevOps }

// Output, rolün ürettiği görev kartının türüdür ("" = eski plan, rol yok).
func (r Role) Output() string {
	return map[Role]string{Architect: "contract", Researcher: "report", Backend: "code", Frontend: "code",
		Reviewer: "review_report", DevOps: "test_report", Writer: "doc"}[r]
}

// parseRole, modelin yazdığı rolü okur. Rol yoksa eski changes_code alanından çıkarılır.
func parseRole(name string, changesCode *bool) (Role, error) {
	r := Role(strings.ToLower(strings.TrimSpace(name)))
	switch {
	case r == "coder":
		return Backend, nil
	case slices.Contains(Roles, r):
		return r, nil
	case r == "" && changesCode != nil && *changesCode:
		return Backend, nil
	case r == "" && changesCode != nil:
		return Researcher, nil
	}
	names := make([]string, len(Roles))
	for i, r := range Roles {
		names[i] = string(r)
	}
	return "", fmt.Errorf("role %q is not valid: use one of %s", name, strings.Join(names, ", "))
}

// SetRole, görevin rolünü değiştirir. Rol yetkileri belirlediği için görev
// yeniden onay bekler.
func (p *Plan) SetRole(id, role string) error {
	n := p.Node(id)
	if n == nil || n.Kind != Leaf {
		return fmt.Errorf("planda %q görevi yok", id)
	}
	r, err := parseRole(role, nil)
	if err != nil {
		return err
	}
	old := *n
	n.Role, n.Writes = r, r.Writes()
	if err := p.validate(); err != nil {
		*n = old
		return err
	}
	n.reset(Draft)
	return nil
}

// reset, görevi temiz bir başlangıçla verilen duruma getirir.
func (n *Node) reset(to Status) {
	n.Status, n.Note, n.Feedback, n.Rejections = to, "", nil, 0
}

// Verdict satırları, denetleyen rolün sonucunun ilk maddesidir.
const (
	Approved = "VERDICT: APPROVED"
	Rejected = "VERDICT: REJECTED"
)

// MaxRework, bir denetleyicinin aynı planda açtırabildiği düzeltme turudur.
const MaxRework = 2

// ErrRejected, düzeltme turları bittiği halde iş reddedildiğinde döner; karar kullanıcınındır.
var ErrRejected = errors.New("düzeltme turları bitti, iş hâlâ reddediliyor; bulguları oku, sonra görevi düzelt (edit) ya da kabul et (done)")

// Reject, denetleyen görevin reddini işler: denetlenen işi yapan en yakın
// görevler bulgularla geri döner, denetleyici onlardan sonra yeniden çalışır.
// Yeniden sıraya giren görevleri döner; denetlenen iş planda yoksa (var olan
// kodu inceleyen bir görev) hiçbir şey değişmez ve boş döner.
func (p *Plan) Reject(gate *Node, findings []string) ([]*Node, error) {
	authors := p.authors(gate, findings)
	if len(authors) == 0 {
		return nil, nil
	}
	if gate.Rejections >= MaxRework {
		return nil, ErrRejected
	}
	gate.Rejections++
	var out []*Node
	for _, n := range authors {
		n.Status, n.Feedback = Locked, findings
		n.Note = fmt.Sprintf("düzeltme %d/%d: %s reddetti", gate.Rejections, MaxRework, gate.ID)
		out = append(out, n)
	}
	// Aradaki denetimler ve raporlar eski işe dayanıyordu.
	for _, n := range p.Leaves() {
		if n != gate && !n.Writes && n.Status == Done && p.reaches(gate, n.ID) &&
			slices.ContainsFunc(authors, func(a *Node) bool { return p.reaches(n, a.ID) }) {
			n.Status, n.Note = Locked, gate.ID+" reddetti; yeniden yapılacak"
			out = append(out, n)
		}
	}
	gate.Status, gate.Feedback, gate.Note = Locked, findings, fmt.Sprintf("reddetti (%d/%d); düzeltme bekliyor", gate.Rejections, MaxRework)
	return append(out, gate), nil
}

// authors, denetlenen işi yapan en yakın görevlerdir. Bulgular bir kısmının
// kimliğini ya da dosyasını anıyorsa yalnızca onlar ve dosyası bilinmeyenler
// (elle bitmiş sayılan görev): hatanın onlarda olmadığı söylenemez.
func (p *Plan) authors(gate *Node, findings []string) []*Node {
	var all, named []*Node
	found := false
	seen := map[string]bool{}
	for next := gate.DependsOn; len(next) > 0; {
		id := next[0]
		next = next[1:]
		if seen[id] {
			continue
		}
		seen[id] = true
		if n := p.Node(id); n.Writes {
			all = append(all, n)
		} else {
			next = append(slices.Clone(next), n.DependsOn...)
		}
	}
	text := strings.Join(findings, "\n")
	for _, n := range all {
		if mentions(text, n.ID) || slices.ContainsFunc(n.Files, func(f string) bool { return mentionsFile(text, f) }) {
			found = true
			named = append(named, n)
		} else if len(n.Files) == 0 {
			named = append(named, n)
		}
	}
	if found {
		return named
	}
	return all
}

// mentions, metnin word'ü daha uzun bir adın parçası olmadan andığını söyler.
func mentions(text, word string) bool {
	return regexp.MustCompile(`(^|[^\pL\pN_/])` + regexp.QuoteMeta(word) + `($|[^\pL\pN_/])`).MatchString(text)
}

// mentionsFile, metnin dosyayı ya da dizinini andığını söyler. Test çıktısı
// çoğu zaman kaynağı değil, yanındaki test dosyasını ve modül adıyla başlayan
// yolu yazar: fiyat/fiyat.go için "uzun/fiyat/fiyat_test.go".
func mentionsFile(text, file string) bool {
	if dir := path.Dir(file); dir != "." {
		file = dir
	}
	return regexp.MustCompile(`(^|[^\pL\pN_])` + regexp.QuoteMeta(file) + `($|[^\pL\pN_])`).MatchString(text)
}

// reaches, n'in doğrudan ya da dolaylı olarak id'ye dayandığını söyler.
func (p *Plan) reaches(n *Node, id string) bool {
	return slices.ContainsFunc(n.DependsOn, func(d string) bool { return d == id || p.reaches(p.Node(d), id) })
}

// Contracts, mimarın bitirdiği görevlerin dosyalarıdır. Bunları yalnızca
// mimar değiştirebilir (tek otorite kuralı).
func (p *Plan) Contracts() []string {
	var out []string
	for _, n := range p.Leaves() {
		if n.Role == Architect {
			out = append(out, n.Files...)
		}
	}
	return out
}

// testLast, planın sonundaki test görevlerini bütün kod görevlerine bağlar.
// Gerçek denemede model birini unuttu: test o görevden önce çalışabilir, reddi
// de ona ulaşmazdı. Ardından kod yazılan bir test görevi sonda değildir.
func (p *Plan) testLast() {
	code := slices.DeleteFunc(p.Leaves(), func(n *Node) bool { return !n.Writes || n.Role == Writer })
	for _, gate := range p.Leaves() {
		if gate.Role != DevOps || slices.ContainsFunc(code, func(n *Node) bool { return p.reaches(n, gate.ID) }) {
			continue
		}
		for _, n := range code {
			if !p.reaches(gate, n.ID) {
				gate.DependsOn = append(gate.DependsOn, n.ID)
			}
		}
	}
}

// NeedsCombinedTest, birden çok görevin kod değiştirdiğini ama birleşik halin
// test edilmediğini söyler. Yazarın belgeleri sayılmaz.
func (p *Plan) NeedsCombinedTest() bool {
	wrote := 0
	for _, n := range p.Leaves() {
		if n.Status == Done && len(n.Files) > 0 && n.Role != Writer {
			wrote++
		}
	}
	return wrote > 1 && !p.TestedTogether()
}

// TestedTogether, kod değiştiren bütün görevlerin birleşik halinin bir devops
// görevinde testten geçtiğini söyler.
func (p *Plan) TestedTogether() bool {
	return slices.ContainsFunc(p.Leaves(), func(gate *Node) bool {
		if gate.Role != DevOps || gate.Status != Done || gate.Note != "" || len(gate.Result) == 0 || gate.Result[0] != Approved {
			return false
		}
		return !slices.ContainsFunc(p.Leaves(), func(n *Node) bool {
			return n.Writes && n.Role != Writer && len(n.Files) > 0 && !p.reaches(gate, n.ID)
		})
	})
}

// TaskArtifact, roller arasında gidip gelen görev kartıdır: alt ajanın
// konuşması değil, yalnızca bunlar aktarılır. Plandan türetilir.
type TaskArtifact struct {
	SchemaVersion      string      `json:"schema_version"`
	ID                 string      `json:"id"`
	NodeID             string      `json:"node_id"`
	FromRole           Role        `json:"from_role"`
	ToRole             Role        `json:"to_role,omitempty"`
	Kind               string      `json:"kind"` // task ya da Role.Output
	Status             Status      `json:"status"`
	Title              string      `json:"title"`
	Task               string      `json:"task,omitempty"`
	AcceptanceCriteria []string    `json:"acceptance_criteria,omitempty"`
	Feedback           []string    `json:"feedback,omitempty"` // önceki turun ret bulguları
	Summary            []string    `json:"summary,omitempty"`
	Files              []string    `json:"files,omitempty"`
	References         []Reference `json:"references,omitempty"`
	// Inputs, görevin dayandığı görevlerin bitirdiği kartlardır.
	Inputs []TaskArtifact `json:"inputs,omitempty"`
}

// Card, görevin kartını ve ona gelen kartları döner.
func (p *Plan) Card(planID, id string) (TaskArtifact, error) {
	n := p.Node(id)
	if n == nil || n.Kind != Leaf {
		return TaskArtifact{}, fmt.Errorf("planda %q görevi yok", id)
	}
	c := TaskArtifact{SchemaVersion: "v1", ID: planID + "-" + id, NodeID: id, FromRole: "orchestrator", ToRole: n.Role, Kind: "task", Status: n.Status,
		Title: n.Title, Task: n.Description, AcceptanceCriteria: n.DoneWhen, Feedback: n.Feedback, Summary: n.Result, Files: n.Files, References: n.References}
	for _, d := range n.DependsOn {
		dep := p.Node(d)
		c.Inputs = append(c.Inputs, TaskArtifact{SchemaVersion: "v1", ID: planID + "-" + d + "-out", NodeID: d, FromRole: dep.Role, ToRole: n.Role,
			Kind: dep.Role.Output(), Status: dep.Status, Title: dep.Title, Summary: dep.Result, Files: dep.Files})
	}
	return c, nil
}
