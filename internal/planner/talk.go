package planner

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

const (
	digestMax     = 400 // kaynak başına özet
	maxReferences = 3   // görev başına kaynak
	maxChat       = 20  // görev başına saklanan sohbet turu
	historyMax    = 1000
)

// Reference, kullanıcının göreve eklediği kaynağın özetidir. İşi yapan ajana
// kaynağın kendisi değil yalnızca Digest verilir.
type Reference struct {
	ID     string   `json:"id"`
	Kind   string   `json:"kind"` // url, file, text
	Source string   `json:"source"`
	Digest []string `json:"digest"`
	Note   string   `json:"note,omitempty"` // kullanıcıya: kaynağın tamamı okunmadı
}

// ChatTurn, göreve özel sohbetin bir turudur. İşi yapan ajan sohbeti görmez;
// ona yalnızca kullanıcının kabul ettiği görev metni ulaşır.
type ChatTurn struct {
	User  string `json:"user"`
	Reply string `json:"reply"`
	// Description ve DoneWhen, modelin önerdiği yeni görev metnidir.
	Description string   `json:"description,omitempty"`
	DoneWhen    []string `json:"done_when,omitempty"`
	Applied     bool     `json:"applied,omitempty"`
}

// Task, adı verilen görevi döner; kök ve modüller görev değildir.
func (p *Plan) Task(id string) (*Node, error) {
	n := p.Node(id)
	if n == nil || n.Kind != Leaf {
		return nil, fmt.Errorf("planda %q görevi yok", id)
	}
	return n, nil
}

func (n *Node) references() string {
	var b strings.Builder
	for _, r := range n.References {
		fmt.Fprintf(&b, "%s (%s):\n", r.Source, r.Kind)
		for _, d := range r.Digest {
			fmt.Fprintf(&b, "- %s\n", d)
		}
	}
	return b.String()
}

// CanRefer, göreve bir kaynak daha eklenip eklenemeyeceğini söyler.
func (p *Plan) CanRefer(id string) error {
	n, err := p.Task(id)
	if err == nil && len(n.References) >= maxReferences {
		err = fmt.Errorf("bir göreve en fazla %d kaynak eklenir; önce birini çıkar", maxReferences)
	}
	return err
}

// AddReference, kaynağı göreve ekler. Göreve giden bilgi değiştiği için görev
// yeniden onay bekler.
func (p *Plan) AddReference(id string, r Reference) error {
	if err := p.CanRefer(id); err != nil {
		return err
	}
	n := p.Node(id)
	old := n.References
	for i := 1; r.ID == "" || slices.ContainsFunc(old, func(o Reference) bool { return o.ID == r.ID }); i++ {
		r.ID = fmt.Sprintf("r%d", i)
	}
	n.References = append(slices.Clone(old), r)
	if err := p.validate(); err != nil {
		n.References = old
		return fmt.Errorf("kaynak eklenemedi: %w", err)
	}
	n.reset(Draft)
	return nil
}

// RemoveReference, kaynağı görevden çıkarır.
func (p *Plan) RemoveReference(id, ref string) error {
	n, err := p.Task(id)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(n.References, func(r Reference) bool { return r.ID == ref })
	if i < 0 {
		return fmt.Errorf("%s görevinde %q kaynağı yok", id, ref)
	}
	n.References = slices.Delete(slices.Clone(n.References), i, i+1)
	n.reset(Draft)
	return nil
}

// Verbatim, özetlenmeye gerek olmayacak kadar kısa metnin satırlarını döner.
func Verbatim(text string) (digest []string, ok bool) {
	if tokens(text) > digestMax {
		return nil, false
	}
	return clean(strings.Split(text, "\n")), true
}

func clean(items []string) (out []string) {
	for _, s := range items {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// ParseDigest, modelin yazdığı özeti okur; sınırı aşan maddeler atılır.
func ParseDigest(answer string) ([]string, error) {
	var d struct {
		Digest []string `json:"digest"`
	}
	if err := DecodeAnswer(answer, &d); err != nil {
		return nil, err
	}
	var out []string
	for _, s := range clean(d.Digest) {
		if tokens(strings.Join(append(slices.Clone(out), s), "\n")) > digestMax {
			break
		}
		out = append(out, s)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("digest is empty or its first item is too long (at most %d tokens in total)", digestMax)
	}
	return out, nil
}

// ParseTurn, modelin sohbet cevabını okur. Uygulanamayacak bir öneri, nedeniyle
// birlikte reddedilir; görevi değiştirmeyen öneri sayılmaz.
func (p *Plan) ParseTurn(id, user, answer string) (*ChatTurn, error) {
	n, err := p.Task(id)
	if err != nil {
		return nil, err
	}
	var d struct {
		Reply       string   `json:"reply"`
		Description string   `json:"new_description"`
		DoneWhen    []string `json:"new_done_when"`
	}
	if err := DecodeAnswer(answer, &d); err != nil {
		return nil, err
	}
	t := &ChatTurn{User: user, Reply: strings.TrimSpace(d.Reply), Description: strings.TrimSpace(d.Description), DoneWhen: clean(d.DoneWhen)}
	if t.Reply == "" {
		return nil, errors.New("reply is empty")
	}
	if t.Description == "" && len(t.DoneWhen) > 0 {
		t.Description = n.Description
	}
	if len(t.DoneWhen) == 0 {
		t.DoneWhen = n.DoneWhen
	}
	if t.Description == "" || t.Description == n.Description && slices.Equal(t.DoneWhen, n.DoneWhen) {
		t.Description, t.DoneWhen = "", nil
		return t, nil
	}
	old := *n
	n.Description, n.DoneWhen = t.Description, t.DoneWhen
	err = p.validate()
	*n = old
	if err != nil {
		return nil, err
	}
	return t, nil
}

// AddTurn, turu görevin sohbetine ekler. Görev metni değişmez.
func (p *Plan) AddTurn(id string, t ChatTurn) error {
	n, err := p.Task(id)
	if err != nil {
		return err
	}
	n.Chat = append(slices.Clone(n.Chat), t)
	n.Chat = n.Chat[max(0, len(n.Chat)-maxChat):]
	return nil
}

// Accept, sohbetin son turunda önerilen görev metnini uygular; etkisi Edit ile
// aynıdır.
func (p *Plan) Accept(id string, deep bool) (indirect []*Node, err error) {
	n, err := p.Task(id)
	if err != nil {
		return nil, err
	}
	if len(n.Chat) == 0 || n.Chat[len(n.Chat)-1].Description == "" || n.Chat[len(n.Chat)-1].Applied {
		return nil, fmt.Errorf("%s görevinin sohbetinde bekleyen bir öneri yok", id)
	}
	t, old := &n.Chat[len(n.Chat)-1], n.DoneWhen
	n.DoneWhen = t.DoneWhen
	if indirect, err = p.Edit(id, t.Description, deep); err != nil {
		n.DoneWhen = old
		return nil, err
	}
	t.Applied = true
	return indirect, nil
}

// History, görevin sohbetinin modele verilecek son kısmıdır.
func (n *Node) History() string {
	out := ""
	for _, t := range slices.Backward(n.Chat) {
		s := "User: " + t.User + "\nYou: " + t.Reply + "\n"
		if t.Description != "" {
			state := "not accepted"
			if t.Applied {
				state = "accepted"
			}
			s += "(you proposed a new task text; " + state + " by the user)\n"
		}
		if out != "" && tokens(s+out) > historyMax {
			break
		}
		out = s + out
	}
	return out
}
