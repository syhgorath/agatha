// Package planner, bir isteği bağımlılıkları olan küçük görevlere bölen planı
// (kök -> modül -> görev) tutar: durumlar, STALE dalgalanması ve görev başına
// 3 halkalı bağlam dilimi (docs/architecture/05). G/Ç yapmaz; eşzamanlı
// kullanım için değildir.
package planner

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Status, bir görevin durumudur. Kök ve modüllerin durumu yoktur.
type Status string

const (
	Draft    Status = "DRAFT"    // kullanıcı henüz onaylamadı
	Locked   Status = "LOCKED"   // onaylandı, çalışmaya hazır
	Building Status = "BUILDING" // alt ajan çalışıyor
	Done     Status = "DONE"
	Failed   Status = "FAILED"
	Stale    Status = "STALE" // dayandığı bir şey değişti; yeniden onay ister
)

// Kind, düğümün katmanıdır.
type Kind string

const (
	Root   Kind = "ROOT"
	Branch Kind = "BRANCH"
	Leaf   Kind = "LEAF"
)

// Sınırlar (docs/specs/configuration-schema.md: orchestration.dag, context_slicing;
// halka değerleri %12 çerçeve payı düşülmüş halleridir).
const (
	MaxNodes    = 50
	ring1Max    = 260
	ring2Max    = 1300
	ring3Max    = 2190
	feedbackMax = 700 // ret bulguları (halkaların dışında)
	rootID      = "root"
	branchPre   = "m"
)

// Node, planın bir düğümüdür.
type Node struct {
	ID          string   `json:"id"`
	Parent      string   `json:"parent,omitempty"`
	Kind        Kind     `json:"kind"`
	Title       string   `json:"title"`
	Description string   `json:"description,omitempty"`
	DoneWhen    []string `json:"done_when,omitempty"`
	DependsOn   []string `json:"depends_on,omitempty"`
	Role        Role     `json:"role,omitempty"`   // "" = rollerden önce yazılmış plan
	Writes      bool     `json:"writes,omitempty"` // dosya değiştirir (worktree'de çalışır)
	Status      Status   `json:"status,omitempty"`
	// Result, görevin bağımlılarına verilen çıktısıdır (alt ajan raporu); ilk
	// satır en kısa özettir.
	Result []string `json:"result,omitempty"`
	Files  []string `json:"files,omitempty"` // değiştirdiği dosyalar
	Note   string   `json:"note,omitempty"`  // kullanıcıya: hata, uyarı ya da STALE nedeni
	// Feedback, son retteki bulgulardır: işi yapan onları düzeltir, denetleyen
	// düzelip düzelmediğine bakar. Görev bitince silinir.
	Feedback   []string `json:"feedback,omitempty"`
	Rejections int      `json:"rejections,omitempty"` // denetleyenin açtırdığı düzeltme turları

	References []Reference `json:"references,omitempty"`
	Chat       []ChatTurn  `json:"chat,omitempty"`
}

// Plan, düğümleri sabit sırada tutar: kök, modüller, görevler.
type Plan struct {
	Request string  `json:"request"`
	Nodes   []*Node `json:"nodes"`
}

// draft, modelin yazdığı biçimdir. Küçük modeller iç içe yapıda sık hata
// yaptığı için görevler düz bir listedir; modüller adlarından çıkarılır.
type draft struct {
	Goal  string `json:"goal"`
	Tasks []struct {
		ID          string   `json:"id"`
		Module      string   `json:"module"`
		Title       string   `json:"title"`
		Description string   `json:"description"`
		DoneWhen    []string `json:"done_when"`
		DependsOn   []string `json:"depends_on"`
		Role        string   `json:"role"`
		ChangesCode *bool    `json:"changes_code"` // rol yoksa kullanılır
	} `json:"tasks"`
}

var leafID = regexp.MustCompile(`^t[0-9]{1,3}$`)

// Parse, modelin cevabındaki JSON'dan bir plan kurar. Hata metni modele geri
// gönderilebilecek kadar açıktır.
func Parse(request, answer string) (*Plan, error) {
	var d draft
	if err := DecodeAnswer(answer, &d); err != nil {
		return nil, err
	}
	if len(d.Tasks) == 0 {
		return nil, errors.New("tasks is empty")
	}
	p := &Plan{Request: request, Nodes: []*Node{{ID: rootID, Kind: Root, Title: "Hedef", Description: strings.TrimSpace(d.Goal)}}}
	modules := map[string]string{}
	var leaves []*Node
	for _, t := range d.Tasks {
		name := strings.TrimSpace(t.Module)
		if name == "" {
			name = "Genel"
		}
		if modules[name] == "" {
			modules[name] = fmt.Sprintf("%s%d", branchPre, len(modules)+1)
			p.Nodes = append(p.Nodes, &Node{ID: modules[name], Parent: rootID, Kind: Branch, Title: name})
		}
		role, err := parseRole(t.Role, t.ChangesCode)
		if err != nil {
			return nil, fmt.Errorf("task %q: %w", t.ID, err)
		}
		leaves = append(leaves, &Node{ID: strings.TrimSpace(t.ID), Parent: modules[name], Kind: Leaf, Title: strings.TrimSpace(t.Title),
			Description: strings.TrimSpace(t.Description), DoneWhen: t.DoneWhen, DependsOn: t.DependsOn, Role: role, Writes: role.Writes(), Status: Draft})
	}
	p.Nodes = append(p.Nodes, leaves...)
	if err := p.validate(); err != nil {
		return p, err
	}
	p.testLast()
	return p, nil
}

// validate, planın çalıştırılabilir bir graf olduğunu denetler.
func (p *Plan) validate() error {
	if len(p.Nodes) > MaxNodes {
		return fmt.Errorf("the plan has %d nodes, at most %d are allowed", len(p.Nodes), MaxNodes)
	}
	seen := map[string]bool{}
	for _, n := range p.Nodes {
		if seen[n.ID] {
			return fmt.Errorf("the id %q is used twice", n.ID)
		}
		seen[n.ID] = true
		if n.Kind == Root {
			if n.Description == "" {
				return errors.New("goal is empty")
			}
			if t := tokens(n.Description); t > ring1Max {
				return fmt.Errorf("goal is too long (%d tokens, at most %d)", t, ring1Max)
			}
		}
		if n.Kind != Leaf {
			continue
		}
		switch {
		case !leafID.MatchString(n.ID):
			return fmt.Errorf("the task id %q is not valid: use t1, t2, t3 …", n.ID)
		case n.Title == "" || n.Description == "":
			return fmt.Errorf("task %s needs a title and a description", n.ID)
		}
		if t := tokens(n.spec() + n.references()); t > ring3Max && len(n.References) > 0 {
			return fmt.Errorf("task %s and its references are too long together (%d tokens, at most %d)", n.ID, t, ring3Max)
		} else if t > ring3Max {
			return fmt.Errorf("task %s is too long (%d tokens, at most %d): split it", n.ID, t, ring3Max)
		}
	}
	for _, n := range p.Leaves() {
		for _, d := range n.DependsOn {
			if dep := p.Node(d); dep == nil || dep.Kind != Leaf {
				return fmt.Errorf("task %s depends on %q, which is not a task in the plan", n.ID, d)
			} else if dep.Role == Writer && n.Role != Writer {
				return fmt.Errorf("task %s depends on %s, but a writer works only after all other tasks", n.ID, d)
			}
		}
	}
	// Çevrim: bağımlılığı kalmayan görevler sırayla ayrılır; ayrılamayan varsa çevrimdedir.
	free, left := map[string]bool{}, p.Leaves()
	for len(left) > 0 {
		var blocked []*Node
		for _, n := range left {
			if slices.ContainsFunc(n.DependsOn, func(d string) bool { return !free[d] }) {
				blocked = append(blocked, n)
			} else {
				free[n.ID] = true
			}
		}
		if len(blocked) == len(left) {
			return fmt.Errorf("the dependencies form a cycle: %s", ids(left))
		}
		left = blocked
	}
	return nil
}

func ids(nodes []*Node) string {
	out := make([]string, len(nodes))
	for i, n := range nodes {
		out[i] = n.ID
	}
	return strings.Join(out, ", ")
}

// Node, kimliği verilen düğümü döner; yoksa nil.
func (p *Plan) Node(id string) *Node {
	i := slices.IndexFunc(p.Nodes, func(n *Node) bool { return n.ID == id })
	if i < 0 {
		return nil
	}
	return p.Nodes[i]
}

// Leaves, görevleri plan sırasıyla döner.
func (p *Plan) Leaves() []*Node {
	var out []*Node
	for _, n := range p.Nodes {
		if n.Kind == Leaf {
			out = append(out, n)
		}
	}
	return out
}

// Ready, onaylanmış ve bağımlılıkları bitmiş görevleri plan sırasıyla döner.
// Reddedilip geri dönen bir görev, eski sonucunu kullanan görevler çalışırken
// başlamaz: onlar bitince STALE olabilsin.
func (p *Plan) Ready() []*Node {
	return slices.DeleteFunc(p.Leaves(), func(n *Node) bool {
		return n.Status != Locked || len(p.Waiting(n)) > 0 ||
			slices.ContainsFunc(p.consumers(n.ID), func(c *Node) bool { return c.Status == Building })
	})
}

// Waiting, görevin henüz bitmemiş bağımlılıklarını döner. Yazar, yazar olmayan
// bütün görevleri bekler: belgeler biten işi anlatır.
func (p *Plan) Waiting(n *Node) []string {
	var out []string
	if n.Role == Writer {
		for _, o := range p.Leaves() {
			if o.Role != Writer && o.Status != Done && !slices.Contains(n.DependsOn, o.ID) {
				out = append(out, o.ID)
			}
		}
	}
	for _, d := range n.DependsOn {
		if dep := p.Node(d); dep == nil || dep.Status != Done {
			out = append(out, d)
		}
	}
	return out
}

// consumers, bağlam dilimi id'yi doğrudan içeren görevlerdir: kökün hepsi,
// modülün kendi görevleri, görevin depends_on ile bağlıları.
func (p *Plan) consumers(id string) []*Node {
	src := p.Node(id)
	return slices.DeleteFunc(p.Leaves(), func(n *Node) bool {
		return src.Kind != Root && n.Parent != id && !slices.Contains(n.DependsOn, id)
	})
}

// Edit, düğümün açıklamasını değiştirir. Değişen görev yeniden onay bekler
// (DRAFT); onu doğrudan kullanan onaylı ya da bitmiş görevler STALE olur.
// Dolaylı etkilenenler yalnızca deep ise işaretlenir; değilse kararı kullanıcı
// versin diye döner (docs/specs/product-behavior-and-eval-plan.md, bölüm 3).
func (p *Plan) Edit(id, description string, deep bool) (indirect []*Node, err error) {
	n := p.Node(id)
	if n == nil {
		return nil, fmt.Errorf("planda %q yok", id)
	}
	old := n.Description
	n.Description = strings.TrimSpace(description)
	if n.Kind == Branch && tokens(n.Description) > ring1Max {
		err = fmt.Errorf("module description is too long (at most %d tokens)", ring1Max)
	} else {
		err = p.validate()
	}
	if err != nil {
		n.Description = old
		return nil, err
	}
	if n.Kind == Leaf {
		n.reset(Draft)
	}
	return p.ripple(id, deep), nil
}

// Remove, bir görevi plandan çıkarır. Başka bir görev ona bağlıysa çıkarmaz.
func (p *Plan) Remove(id string) error {
	n := p.Node(id)
	if n == nil || n.Kind != Leaf {
		return fmt.Errorf("planda %q görevi yok", id)
	}
	if c := p.consumers(id); len(c) > 0 {
		return fmt.Errorf("%s çıkarılamaz: şu görevler ona bağlı: %s", id, ids(c))
	}
	if len(p.Leaves()) == 1 {
		return errors.New("plandaki tek görev çıkarılamaz")
	}
	p.Nodes = slices.DeleteFunc(p.Nodes, func(o *Node) bool { return o == n })
	return nil
}

func (p *Plan) ripple(id string, deep bool) (indirect []*Node) {
	seen, next := map[string]bool{id: true}, []string{id}
	for hop := 1; len(next) > 0; hop++ {
		var following []string
		for _, src := range next {
			for _, c := range p.consumers(src) {
				if seen[c.ID] {
					continue
				}
				seen[c.ID] = true
				following = append(following, c.ID)
				if c.Status == Draft || c.Status == Stale {
					continue // zaten onay bekliyor
				}
				if hop == 1 || deep {
					c.Status, c.Note = Stale, src+" değişti"
				} else {
					indirect = append(indirect, c)
				}
			}
		}
		next = following
	}
	return indirect
}

// Approve, onay bekleyen görevleri (DRAFT, STALE) LOCKED yapar ve onları
// döner. only boş değilse yalnızca adı geçenler onaylanır.
func (p *Plan) Approve(only ...string) ([]*Node, error) {
	for _, id := range only {
		if n := p.Node(id); n == nil || n.Kind != Leaf {
			return nil, fmt.Errorf("planda %q görevi yok", id)
		}
	}
	var out []*Node
	for _, n := range p.Leaves() {
		if (n.Status == Draft || n.Status == Stale) && (len(only) == 0 || slices.Contains(only, n.ID)) {
			n.reset(Locked)
			out = append(out, n)
		}
	}
	return out, nil
}

// Complete, biten görevin sonucunu yazar. Sonucu değiştiyse eski sonuca göre
// bitmiş bağımlılar STALE olur ve döner; henüz çalışmamışlar sonucu zaten taze alır.
func (p *Plan) Complete(n *Node, result, files []string, note string) (stale []*Node) {
	changed := !slices.Equal(n.Result, result) || !slices.Equal(n.Files, files)
	if n.Writes && len(n.Feedback) > 0 { // düzeltme turu yalnızca kendi dosyalarını bildirir
		for _, f := range n.Files {
			if !slices.Contains(files, f) {
				files = append(slices.Clone(files), f)
			}
		}
	}
	n.reset(Done)
	n.Status, n.Result, n.Files, n.Note = Done, result, files, note
	if !changed {
		return nil
	}
	for _, c := range p.consumers(n.ID) {
		if c.Status == Done {
			c.Status, c.Note = Stale, n.ID+" yeniden yapıldı ve sonucu değişti"
			stale = append(stale, c)
		}
	}
	return stale
}

// Requeue, yarıda kalmış (interrupted) ve retryFailed ise başarısız olmuş
// görevleri yeniden sıraya koyar.
func (p *Plan) Requeue(retryFailed bool) {
	for _, n := range p.Leaves() {
		switch {
		case n.Status == Building:
			n.Status, n.Note = Locked, ""
		case retryFailed && n.Status == Failed:
			n.Status, n.Note, n.Rejections = Locked, "", 0
		}
	}
}
