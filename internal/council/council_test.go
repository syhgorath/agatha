package council

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func prop(id, topic, text string) string {
	return fmt.Sprintf(`{"id":%q,"topic":%q,"decision":%q,"reason":"çünkü"}`, id, topic, text)
}

func answer(decisions ...string) string {
	return `{"points":["bulgu"],"decisions":[` + strings.Join(decisions, ",") + `],"questions":[]}`
}

var review = &Review{Risks: []Risk{{"a", "b"}, {"c", "d"}}}

func talk(t *testing.T, s *Session, decisions ...string) {
	t.Helper()
	p, err := s.ParseProposal(answer(decisions...))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddRound("mesaj", p, review); err != nil {
		t.Fatal(err)
	}
}

func ledger(s *Session) string {
	var out []string
	for _, d := range s.Decisions {
		out = append(out, fmt.Sprintf("%s:%s:%s", d.ID, d.Text, d.Status))
	}
	return strings.Join(out, " ")
}

func TestReviewNeedsTwoDifferentRisks(t *testing.T) {
	one := `{"risk":"Disk dolar","mitigation":"sınır koy"}`
	for _, c := range []string{``, one, one + `,{"risk":" disk  DOLAR ","mitigation":"x"}`, one + `,{"risk":"","mitigation":"x"}`} {
		if _, err := ParseReview(`{"points":[],"risks":[` + c + `]}`); err == nil || !strings.Contains(err.Error(), "at least 2") {
			t.Errorf("%s: err = %v", c, err)
		}
	}
	r, err := ParseReview(`{"points":["1","2"," ","3","4","5"],"risks":[` + one + `,{"risk":"Ağ kopar","mitigation":""}]}`)
	if err != nil || len(r.Risks) != 2 || !slices.Equal(r.Points, []string{"1", "2", "3", "4"}) {
		t.Fatalf("%+v, %v", r, err)
	}
}

func TestProposalRejects(t *testing.T) {
	s := &Session{Topic: "x"}
	var many []string
	for i := range maxDecisions + 1 {
		many = append(many, prop("", fmt.Sprint("konu", i), "karar"))
	}
	for name, c := range map[string]struct{ json, want string }{
		"no json":   {"fikrim yok", "no JSON"},
		"empty":     {`{"points":["yalnızca bulgu"]}`, "no decisions"},
		"no text":   {answer(prop("k1", "db", " ")), "needs a topic"},
		"long":      {answer(prop("k1", "db", strings.Repeat("a", 600))), "too long"},
		"many":      {answer(many...), "at most 8"},
		"duplicate": {answer(prop("k1", "db", "a"), prop("k1", "db", "b")), "two decisions"},
	} {
		if _, err := s.ParseProposal(c.json); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
	}
	if len(s.Decisions) != 0 {
		t.Fatal("parsing changed the ledger")
	}
	if _, err := s.ParseProposal(`{"questions":["hangi veritabanı?"]}`); err != nil {
		t.Fatal(err)
	}
}

// Kullanıcının onayladığı kararı konsey değiştiremez; açık öneri güncellenir.
func TestCouncilCannotChangeADecision(t *testing.T) {
	now := time.Now()
	s := &Session{Topic: "x"}
	talk(t, s, prop("k1", "db", "SQLite"), prop("k2", "dil", "Go"))
	if err := s.Decide(now, "k1"); err != nil || s.Decision("k1").DecidedAt == nil {
		t.Fatal(err)
	}
	for _, d := range []string{prop("k1", "db", "Postgres"), prop("k9", " DB ", "Postgres")} {
		if _, err := s.ParseProposal(answer(d)); err == nil || !strings.Contains(err.Error(), "already decided k1") {
			t.Fatalf("err = %v", err)
		}
	}
	// Aynen tekrar edilen karar durumunu korur; açık öneri değişir, yenisi eklenir.
	talk(t, s, prop("k1", "db", "sqlite"), prop("k2", "dil", "Rust"), prop("k7", "test", "tablo"))
	if got := ledger(s); got != "k1:SQLite:DECIDED k2:Rust:PROPOSED k3:tablo:PROPOSED" {
		t.Fatal(got)
	}
	if s.Decision("k2").Note != "önceki öneri: Go" || !slices.Equal(s.Open(), []string{"k2", "k3"}) {
		t.Fatalf("%+v", s.Decision("k2"))
	}
	// Reddedilen karar aynen önerilirse reddedilmiş kalır, değişirse yeniden açılır.
	s.Reject("k2", "Rust bilmiyorum")
	talk(t, s, prop("k2", "dil", "Rust"))
	if s.Decision("k2").Status != Rejected || !strings.Contains(s.Ledger(), "the user's reason: Rust bilmiyorum") {
		t.Fatal(s.Ledger())
	}
	talk(t, s, prop("k2", "dil", "Go"))
	if s.Decision("k2").Status != Proposed {
		t.Fatal(ledger(s))
	}
}

func TestLockRules(t *testing.T) {
	now := time.Now()
	s := &Session{Topic: "x"}
	talk(t, s, prop("k1", "db", "SQLite"), prop("k2", "dil", "Go"))
	if err := s.CanLock(); err == nil || !strings.Contains(err.Error(), "onaylanmış karar yok") || !strings.Contains(err.Error(), "k1, k2") {
		t.Fatalf("err = %v", err)
	}
	if err := s.Decide(now, "k1", "k9"); err == nil || s.Decision("k1").Status != Proposed {
		t.Fatal("a wrong id decided another decision")
	}
	s.Amend(now, "k1", "Postgres")
	if err := s.CanLock(); err == nil || strings.Contains(err.Error(), "onaylanmış") || !strings.Contains(err.Error(), "k2") {
		t.Fatalf("err = %v", err)
	}
	s.Reject("k2", "")
	if err := s.CanLock(); err != nil {
		t.Fatal(err)
	}
	if r := s.Rules(); len(r) != 1 || r[0].Text != "db: Postgres" || strings.Contains(s.Request(), "k2") {
		t.Fatalf("rules = %v", r)
	}
	if err := s.Amend(now, "k1", " "); err == nil {
		t.Fatal("empty decision")
	}
	s.PlanID = "p1"
	for name, err := range map[string]error{"talk": s.CanTalk(), "round": s.AddRound("", &Proposal{}, review), "decide": s.Decide(now, "k1"), "reject": s.Reject("k1", ""), "lock": s.CanLock()} {
		if err == nil || !strings.Contains(err.Error(), "p1") {
			t.Errorf("%s on a locked council: %v", name, err)
		}
	}
}

func TestRoundLimitAndContext(t *testing.T) {
	s := &Session{Topic: "x"}
	for i := range MaxRounds {
		p := &Proposal{Points: []string{fmt.Sprintf("nokta%d", i)}}
		if err := s.AddRound("", p, review); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CanTalk(); err == nil {
		t.Fatal("no round limit")
	}
	if l := s.LastRound(); !strings.Contains(l, "nokta5") || strings.Contains(l, "nokta4") || !strings.Contains(l, "risk: a -> b") {
		t.Fatalf("last round = %q", l)
	}
}

func TestParseIntent(t *testing.T) {
	for msg, want := range map[string]string{
		"Planı kilitle.": "lock", "PLANI KİLİTLE!": "lock", "lock plan": "lock",
		"planı kilitleme": "talk", "planı kilitle ama k2'yi değiştir": "talk", "sence planı kilitle desem ne olur": "talk",
		"k1 onaylıyorum": "ok k1", "K1 ve k2'yi onayla": "ok k1 k2", "k1, k3 tamam": "ok k1 k3",
		"tamam": "ok", "Tamam böyle yapalım": "ok", "hepsini onaylıyorum": "ok all", "hepsi tamam": "ok all",
		"onaylamıyorum": "talk", "k1 tamam ama k2 olmaz": "talk", "k1 değil k2 onayla": "talk", "k1": "talk", "": "talk",
		"tamam değil": "talk", "hepsini k1 onayla": "talk", "k1 yerine Postgres olsun": "talk",
	} {
		in := ParseIntent(msg)
		got := map[IntentKind]string{Talk: "talk", Approve: "ok", Lock: "lock"}[in.Kind]
		if in.Kind == Approve {
			if in.All {
				got += " all"
			}
			got = strings.Join(append([]string{got}, in.IDs...), " ")
		}
		if got != want {
			t.Errorf("%q = %q, want %q", msg, got, want)
		}
	}
}
