package planner

import (
	"slices"
	"strings"
	"testing"
)

func TestReferences(t *testing.T) {
	p := chain(t)
	add := func(source string, digest ...string) error {
		return p.AddReference("t1", Reference{Kind: "url", Source: source, Digest: digest})
	}
	if err := add("a", "A ÖZETİ"); err != nil || statuses(p) != "DRAFT LOCKED LOCKED LOCKED" {
		t.Fatalf("%v %s", err, statuses(p))
	}
	if s, _ := p.Slice("t1"); !strings.Contains(s.References, "A ÖZETİ") || strings.Contains(s.Task, "A ÖZETİ") {
		t.Errorf("slice = %+v", s)
	}
	if s, _ := p.Slice("t2"); s.References != "" {
		t.Errorf("another task got the reference: %+v", s)
	}
	if c, _ := p.Card("p", "t1"); len(c.References) != 1 {
		t.Errorf("card = %+v", c)
	}
	add("b", "B")
	if err := p.RemoveReference("t1", "r1"); err != nil {
		t.Fatal(err)
	}
	p.Approve()
	add("c", "C")
	var got []string
	for _, r := range p.Node("t1").References {
		got = append(got, r.ID+r.Source)
	}
	if !slices.Equal(got, []string{"r2b", "r1c"}) || p.Node("t1").Status != Draft {
		t.Errorf("references = %v, %s", got, p.Node("t1").Status)
	}
	p.Approve()
	if err := add("uzun", strings.Repeat("kelime ", 2000)); err == nil || len(p.Node("t1").References) != 2 || p.Node("t1").Status != Locked {
		t.Errorf("a reference that does not fit: %v, %d", err, len(p.Node("t1").References))
	}
	add("d", "D")
	if err := add("e", "E"); err == nil || !strings.Contains(err.Error(), "en fazla 3") {
		t.Errorf("fourth reference: %v", err)
	}
	p.Approve()
	if p.RemoveReference("t1", "r1"); p.Node("t1").Status != Draft {
		t.Error("removing a reference must ask for approval again")
	}
	for _, err := range []error{p.RemoveReference("t1", "r9"), p.RemoveReference("m1", "r1"), p.AddReference("root", Reference{}), p.AddReference("t9", Reference{})} {
		if err == nil {
			t.Error("a wrong id was accepted")
		}
	}
}

func TestDigests(t *testing.T) {
	if d, ok := Verbatim("bir\n\n  iki \n"); !ok || !slices.Equal(d, []string{"bir", "iki"}) {
		t.Errorf("short text = %v %v", d, ok)
	}
	long := strings.Repeat("kelime ", 300)
	if _, ok := Verbatim(long); ok {
		t.Error("a long text was kept as it is")
	}
	if d, err := ParseDigest(`{"digest":[" a ","","b","` + long + `","c"]}`); err != nil || !slices.Equal(d, []string{"a", "b"}) {
		t.Errorf("digest = %v, %v", d, err)
	}
	for _, in := range []string{"özet", `{"digest":[]}`, `{"digest":["` + long + `"]}`} {
		if d, err := ParseDigest(in); err == nil {
			t.Errorf("%.30s = %v", in, d)
		}
	}
}

func TestChatProposesAndOnlyTheUserAccepts(t *testing.T) {
	p := chain(t)
	n := p.Node("t1")
	before := n.Description
	n.DoneWhen = []string{"eski ölçüt"}
	turn := func(answer string) *ChatTurn {
		t.Helper()
		c, err := p.ParseTurn("t1", "soru", answer)
		if err != nil {
			t.Fatal(err)
		}
		if err := p.AddTurn("t1", *c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	if _, err := p.Accept("t1", false); err == nil {
		t.Error("accepted without a proposal")
	}
	turn(`{"reply":"açıklama"}`)
	if c := turn(`{"reply":"aynı","new_description":"` + before + `","new_done_when":["eski ölçüt"]}`); c.Description != "" {
		t.Errorf("an unchanged text counts as a proposal: %+v", c)
	}
	if _, err := p.Accept("t1", false); err == nil {
		t.Error("accepted a turn without a proposal")
	}
	c := turn(`{"reply":"öneri","new_description":"YENİ METİN"}`)
	if n.Description != before || statuses(p) != "LOCKED LOCKED LOCKED LOCKED" || !slices.Equal(c.DoneWhen, []string{"eski ölçüt"}) {
		t.Fatalf("talking changed the task: %q %s %+v", n.Description, statuses(p), c)
	}
	if s, _ := p.Slice("t1"); strings.Contains(s.Task+s.Goal+s.Results+s.References+s.Feedback, "öneri") {
		t.Errorf("the worker sees the conversation: %+v", s)
	}
	indirect, err := p.Accept("t1", false)
	if err != nil || n.Description != "YENİ METİN" || statuses(p) != "DRAFT STALE LOCKED LOCKED" || ids(indirect) != "t3" {
		t.Fatalf("accept: %v %q %s", err, n.Description, statuses(p))
	}
	if _, err := p.Accept("t1", false); err == nil {
		t.Error("the same proposal was applied twice")
	}
	if c := turn(`{"reply":"ölçüt","new_done_when":["yeni ölçüt"]}`); c.Description != "YENİ METİN" {
		t.Errorf("only the checks change: %+v", c)
	}
	if p.Accept("t1", false); !slices.Equal(n.DoneWhen, []string{"yeni ölçüt"}) {
		t.Errorf("done_when = %v", n.DoneWhen)
	}
	h := n.History()
	if !strings.Contains(h, "User: soru\nYou: açıklama") || strings.Count(h, "; accepted") != 2 {
		t.Errorf("history = %s", h)
	}
	for _, in := range []string{"düz metin", `{"reply":" "}`, `{"reply":"a","new_description":"` + strings.Repeat("uzun ", 3000) + `"}`} {
		if c, err := p.ParseTurn("t1", "s", in); err == nil {
			t.Errorf("%.40s = %+v", in, c)
		}
	}
	if n.Description != "YENİ METİN" {
		t.Error("a refused proposal stayed in the task")
	}
	for i := range maxChat + 5 {
		p.AddTurn("t1", ChatTurn{User: strings.Repeat("x", i+1) + " " + strings.Repeat("kelime ", 50), Reply: "r"})
	}
	if h := n.History(); len(n.Chat) != maxChat || tokens(h) > historyMax+50 || !strings.Contains(h, "User: "+strings.Repeat("x", maxChat+5)+" ") {
		t.Errorf("%d turns, history %d tokens", len(n.Chat), tokens(h))
	}
	if p.AddTurn("m1", ChatTurn{}) == nil {
		t.Error("a module has no conversation")
	}
}
