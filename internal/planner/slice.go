package planner

import (
	"errors"
	"fmt"
	"strings"

	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/memory"
)

// ErrTooManyResults, bağımlılıkların en kısa halleri bile dilime sığmadığında
// döner: görev çok fazla şeye dayanıyor, bölünmelidir.
var ErrTooManyResults = errors.New("bağımlılıkların sonuçları bağlama sığmıyor; görevi bölün")

// Slice, bir görevin alt ajanına verilen bağlamdır; planın geri kalanı verilmez.
type Slice struct {
	Goal    string // halka 1: kök
	Results string // halka 2: modül ve doğrudan bağımlılıkların sonuçları
	Task    string // halka 3: görevin kendisi
	// References, kullanıcının eklediği kaynakların özetidir (yoksa boş). Web
	// sayfasından gelebildiği için alt ajana veri olarak verilir.
	References string
	// Feedback, ret bulgularıdır (yoksa boş). Dosya okumuş bir modelden geldiği
	// için alt ajana veri olarak verilir.
	Feedback string
}

func tokens(s string) int {
	return memory.EstimateTokens([]llm.Message{{Content: s}})
}

func (n *Node) spec() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\n%s\n", n.Title, n.Description)
	if len(n.DoneWhen) > 0 {
		b.WriteString("\nDone when:\n")
		for _, c := range n.DoneWhen {
			fmt.Fprintf(&b, "- %s\n", c)
		}
	}
	return b.String()
}

// result, görevin çıktısını verilen ayrıntıda yazar: 0 tam, 1 ilk madde, 2 yalnızca dosyalar.
func (n *Node) result(detail int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s (%s)", n.ID, n.Title)
	if n.Role != "" {
		fmt.Fprintf(&b, " by %s, %s", n.Role, n.Role.Output())
	}
	b.WriteString(":\n")
	if n.Role == Architect {
		b.WriteString("- This contract is locked. Follow it exactly; do not change its files.\n")
	}
	switch {
	case detail == 0:
		for _, r := range n.Result {
			fmt.Fprintf(&b, "- %s\n", r)
		}
	case detail == 1 && len(n.Result) > 0:
		fmt.Fprintf(&b, "- %s\n", n.Result[0])
	}
	if len(n.Files) > 0 {
		fmt.Fprintf(&b, "- files: %s\n", strings.Join(n.Files, ", "))
	}
	return b.String()
}

// Slice, görevin bağlamını planın şu anki halinden kurar. Görev metni ve hedef
// kısaltılmaz (sınırları plan yazılırken denetlenir); sığmayan bağımlılık
// sonuçları kademeli olarak kısaltılır.
func (p *Plan) Slice(id string) (Slice, error) {
	n := p.Node(id)
	s := Slice{Goal: p.Node(rootID).Description, Task: n.spec(), References: n.references()}
	if len(n.Result) > 0 && !n.Role.Gate() { // STALE ya da ret sonrası yeniden yapım
		why := "Something it depends on has changed since: check the existing work and change only what is needed."
		if len(n.Feedback) > 0 {
			why = "It was checked and rejected: fix the problems that were found and change nothing else."
		}
		prev := s.Task + "\nThis task was already done once and its result is in the workspace. " + why + " Earlier result:\n" + n.result(0)
		if tokens(prev+s.References) <= ring3Max {
			s.Task = prev
		}
	}
	for _, f := range n.Feedback {
		if s.Feedback != "" && tokens(s.Feedback+f) > feedbackMax {
			break
		}
		s.Feedback += "- " + f + "\n"
	}
	for detail := 0; detail <= 2; detail++ {
		s.Results = ""
		if b := p.Node(n.Parent); b.Description != "" {
			s.Results = b.Title + ": " + b.Description + "\n"
		}
		for _, d := range n.DependsOn {
			s.Results += p.Node(d).result(detail)
		}
		if tokens(s.Results) <= ring2Max {
			return s, nil
		}
	}
	return s, ErrTooManyResults
}
