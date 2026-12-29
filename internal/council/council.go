// Package council, kod yazılmadan önce bir konunun tartışıldığı konsey
// oturumunu tutar: turlar, karar defteri ve planı kilitleme kuralları
// (docs/architecture/06). G/Ç yapmaz; eşzamanlı kullanım için değildir.
package council

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/syhgorath/agatha/internal/planner"
)

// Status, bir kararın durumudur. Kararı yalnızca kullanıcı kesinleştirir.
type Status string

const (
	Proposed Status = "PROPOSED" // konsey önerdi, kullanıcı karar vermedi
	Decided  Status = "DECIDED"  // kullanıcı onayladı
	Rejected Status = "REJECTED"
)

// Sınırlar (docs/specs/configuration-schema.md: orchestration.council).
const (
	MaxRounds       = 6
	maxPoints       = 4
	minRisks        = 2
	maxDecisions    = 8   // açık ve onaylı kararların toplamı
	maxDecisionText = 500 // karakter
	maxPointText    = 500
)

// Decision, karar defterinin bir kaydıdır.
type Decision struct {
	ID        string     `json:"id"`
	Topic     string     `json:"topic"`
	Text      string     `json:"text"`
	Reason    string     `json:"reason,omitempty"`
	Status    Status     `json:"status"`
	Note      string     `json:"note,omitempty"` // ret nedeni ya da önceki hali
	DecidedAt *time.Time `json:"decided_at,omitempty"`
}

// Risk, kontrolcünün bir itirazıdır.
type Risk struct {
	Scenario   string `json:"risk"`
	Mitigation string `json:"mitigation"`
}

// Round, bir tartışma turudur: önce araştırmacı, sonra kontrolcü konuşur.
type Round struct {
	User      string   `json:"user,omitempty"` // turu başlatan kullanıcı mesajı
	Points    []string `json:"points,omitempty"`
	Questions []string `json:"questions,omitempty"`
	Review    []string `json:"review,omitempty"`
	Risks     []Risk   `json:"risks,omitempty"`
}

// Session, bir konsey oturumudur.
type Session struct {
	Topic     string      `json:"topic"`
	Decisions []*Decision `json:"decisions,omitempty"`
	Rounds    []*Round    `json:"rounds,omitempty"`
	PlanID    string      `json:"plan_id,omitempty"` // doluysa kilitlendi: BUILD
}

// Proposal, araştırmacının cevabıdır. Küçük modeller için düz bir yapıdır.
type Proposal struct {
	Points    []string `json:"points"`
	Questions []string `json:"questions"`
	Decisions []struct {
		ID       string `json:"id"`
		Topic    string `json:"topic"`
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	} `json:"decisions"`
}

// Review, kontrolcünün cevabıdır.
type Review struct {
	Points []string `json:"points"`
	Risks  []Risk   `json:"risks"`
}

// ParseProposal, araştırmacının cevabını okur ve deftere uygunluğunu denetler.
// Hata metni modele geri gönderilebilecek kadar açıktır.
func (s *Session) ParseProposal(answer string) (*Proposal, error) {
	var p Proposal
	if err := planner.DecodeAnswer(answer, &p); err != nil {
		return nil, err
	}
	p.Points, p.Questions = short(p.Points), short(p.Questions)
	if len(p.Decisions)+len(p.Questions) == 0 && (len(s.Rounds) == 0 || len(p.Points) == 0) {
		return nil, errors.New("it has no decisions and no questions")
	}
	if len(p.Decisions) == 0 {
		return &p, nil
	}
	trial := s.clone()
	return &p, trial.propose(&p)
}

// ParseReview, kontrolcünün cevabını okur. En az iki farklı risk yoksa tur geçersizdir.
func ParseReview(answer string) (*Review, error) {
	var r Review
	if err := planner.DecodeAnswer(answer, &r); err != nil {
		return nil, err
	}
	r.Points = short(r.Points)
	seen := map[string]bool{}
	r.Risks = slices.DeleteFunc(r.Risks, func(k Risk) bool {
		key := fold(k.Scenario)
		dup := key == "" || seen[key]
		seen[key] = true
		return dup
	})
	if len(r.Risks) < minRisks {
		return nil, fmt.Errorf("it has %d different risks, at least %d are required", len(r.Risks), minRisks)
	}
	r.Risks = r.Risks[:min(len(r.Risks), maxPoints)]
	for i := range r.Risks {
		r.Risks[i] = Risk{clip(r.Risks[i].Scenario), clip(r.Risks[i].Mitigation)}
	}
	return &r, nil
}

// CanTalk, yeni bir tur açılıp açılamayacağını söyler.
func (s *Session) CanTalk() error {
	switch {
	case s.PlanID != "":
		return s.locked()
	case len(s.Rounds) >= MaxRounds:
		return fmt.Errorf("konsey %d tur konuştu, sınır bu. Açık kararları onayla ya da reddet, sonra planı kilitle", MaxRounds)
	}
	return nil
}

func (s *Session) locked() error {
	return fmt.Errorf("bu konsey kilitlendi (plan %s); değişiklik için: agentd plan edit", s.PlanID)
}

// AddRound, tamamlanan turu ve önerilen kararları deftere işler.
func (s *Session) AddRound(user string, p *Proposal, r *Review) error {
	if err := s.CanTalk(); err != nil {
		return err
	}
	if err := s.propose(p); err != nil {
		return err
	}
	s.Rounds = append(s.Rounds, &Round{User: user, Points: p.Points, Questions: p.Questions, Review: r.Points, Risks: r.Risks})
	return nil
}

// propose, önerilen kararları deftere yazar. Kullanıcının onayladığı bir
// kararı konsey değiştiremez.
func (s *Session) propose(p *Proposal) error {
	touched := map[string]bool{}
	for _, d := range p.Decisions {
		topic, text, reason := strings.TrimSpace(d.Topic), strings.TrimSpace(d.Decision), clip(d.Reason)
		if topic == "" || text == "" {
			return errors.New("every decision needs a topic and a decision")
		}
		if n := len([]rune(topic + text)); n > maxDecisionText {
			return fmt.Errorf("the decision %q is too long (%d characters, at most %d)", clipTo(topic, 60), n, maxDecisionText)
		}
		old := s.Decision(d.ID)
		if old == nil {
			if i := slices.IndexFunc(s.Decisions, func(o *Decision) bool { return fold(o.Topic) == fold(topic) }); i >= 0 {
				old = s.Decisions[i]
			}
		}
		switch {
		case old == nil:
			old = &Decision{ID: fmt.Sprintf("k%d", len(s.Decisions)+1)}
			s.Decisions = append(s.Decisions, old)
		case touched[old.ID]:
			return fmt.Errorf("two decisions are about %s (%s); write one", old.ID, old.Topic)
		case fold(old.Text) == fold(text):
			touched[old.ID] = true
			continue // aynı karar: durumu ve kullanıcının notu korunur
		case old.Status == Decided:
			return fmt.Errorf("the user already decided %s (%s) and you must not change it; leave it out of decisions and write your concern in points", old.ID, old.Topic)
		default:
			old.Note = "önceki öneri: " + old.Text
		}
		touched[old.ID] = true
		old.Topic, old.Text, old.Reason, old.Status = topic, text, reason, Proposed
	}
	if n := len(s.with(Proposed)) + len(s.with(Decided)); n > maxDecisions {
		return fmt.Errorf("there would be %d decisions, at most %d are allowed; keep only the important ones", n, maxDecisions)
	}
	return nil
}

// Decision, kimliği verilen kararı döner; yoksa nil.
func (s *Session) Decision(id string) *Decision {
	i := slices.IndexFunc(s.Decisions, func(d *Decision) bool { return d.ID == strings.TrimSpace(id) })
	if i < 0 {
		return nil
	}
	return s.Decisions[i]
}

func (s *Session) with(st Status) []*Decision {
	return slices.DeleteFunc(slices.Clone(s.Decisions), func(d *Decision) bool { return d.Status != st })
}

// Open, kullanıcının henüz karar vermediği önerilerin kimlikleridir.
func (s *Session) Open() []string { return idsOf(s.with(Proposed)) }

func idsOf(list []*Decision) []string {
	out := make([]string, len(list))
	for i, d := range list {
		out[i] = d.ID
	}
	return out
}

// Decide, kararları kullanıcının onayıyla kesinleştirir. Kimliklerden biri
// yoksa hiçbirini değiştirmez.
func (s *Session) Decide(now time.Time, ids ...string) error {
	list, err := s.pick(ids)
	if err != nil {
		return err
	}
	for _, d := range list {
		if d.Status != Decided {
			d.Status, d.Note, d.DecidedAt = Decided, "", &now
		}
	}
	return s.tooMany()
}

// Amend, kararı kullanıcının kendi metniyle kesinleştirir.
func (s *Session) Amend(now time.Time, id, text string) error {
	list, err := s.pick([]string{id})
	if err != nil {
		return err
	}
	text = strings.TrimSpace(text)
	if n := len([]rune(list[0].Topic + text)); text == "" || n > maxDecisionText {
		return fmt.Errorf("karar metni boş olamaz ve konusuyla birlikte en fazla %d karakter olabilir", maxDecisionText)
	}
	d := list[0]
	d.Text, d.Reason, d.Status, d.Note, d.DecidedAt = text, "kullanıcının kararı", Decided, "", &now
	return s.tooMany()
}

func (s *Session) tooMany() error {
	if n := len(s.with(Proposed)) + len(s.with(Decided)); n > maxDecisions {
		return fmt.Errorf("en fazla %d karar açık ya da onaylı olabilir; önce birini reddet", maxDecisions)
	}
	return nil
}

// Reject, kararı reddeder; onaylanmış bir karar da böyle geri alınır.
func (s *Session) Reject(id, reason string) error {
	list, err := s.pick([]string{id})
	if err != nil {
		return err
	}
	list[0].Status, list[0].Note, list[0].DecidedAt = Rejected, clip(reason), nil
	return nil
}

func (s *Session) pick(ids []string) ([]*Decision, error) {
	if s.PlanID != "" {
		return nil, s.locked()
	}
	var out []*Decision
	for _, id := range ids {
		d := s.Decision(id)
		if d == nil {
			return nil, fmt.Errorf("karar defterinde %q yok", id)
		}
		out = append(out, d)
	}
	return out, nil
}

// CanLock, planın kilitlenebilir olup olmadığını denetler ve eksikleri sayar.
func (s *Session) CanLock() error {
	if s.PlanID != "" {
		return s.locked()
	}
	var missing []string
	if len(s.with(Decided)) == 0 {
		missing = append(missing, "onaylanmış karar yok")
	}
	if open := s.Open(); len(open) > 0 {
		missing = append(missing, "karar bekleyen öneriler var: "+strings.Join(open, ", "))
	}
	if len(missing) > 0 {
		return fmt.Errorf("plan kilitlenemez: %s", strings.Join(missing, "; "))
	}
	return nil
}

// Rules, onaylanmış kararları planın kuralları olarak döner.
func (s *Session) Rules() []planner.Rule {
	var out []planner.Rule
	for _, d := range s.with(Decided) {
		out = append(out, planner.Rule{ID: d.ID, Text: d.Topic + ": " + d.Text})
	}
	return out
}

// Request, kilitlenen konseyden plan yazdırma isteğidir.
func (s *Session) Request() string {
	var b strings.Builder
	b.WriteString(s.Topic + "\n\nThe user already made these decisions. The plan must follow all of them. Write the id of a decision (for example k1) into the description of every task it applies to:\n")
	for _, r := range s.Rules() {
		fmt.Fprintf(&b, "- %s %s\n", r.ID, r.Text)
	}
	return b.String()
}

// Ledger, karar defterini modele verilecek biçimde yazar.
func (s *Session) Ledger() string {
	var b strings.Builder
	for _, d := range s.Decisions {
		fmt.Fprintf(&b, "%s [%s] %s: %s", d.ID, d.Status, d.Topic, d.Text)
		if d.Status == Rejected && d.Note != "" {
			fmt.Fprintf(&b, " (the user's reason: %s)", d.Note)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// LastRound, son turu modele verilecek biçimde yazar. Daha eskiler
// verilmez: kalıcı olan karar defteridir, bağlam küçük kalır.
func (s *Session) LastRound() string {
	if len(s.Rounds) == 0 {
		return ""
	}
	r := s.Rounds[len(s.Rounds)-1]
	var b strings.Builder
	line := func(who string, items ...string) {
		for _, t := range items {
			fmt.Fprintf(&b, "%s: %s\n", who, t)
		}
	}
	line("researcher", r.Points...)
	line("researcher asks", r.Questions...)
	line("reviewer", r.Review...)
	for _, k := range r.Risks {
		line("risk", k.Scenario+" -> "+k.Mitigation)
	}
	return b.String()
}

func (s *Session) clone() *Session {
	c := *s
	c.Decisions = make([]*Decision, len(s.Decisions))
	for i, d := range s.Decisions {
		cp := *d
		c.Decisions[i] = &cp
	}
	return &c
}

// short, boş maddeleri atar ve listeyi tur başına sınıra indirir.
func short(items []string) []string {
	var out []string
	for _, t := range items {
		if t = clip(t); t != "" && len(out) < maxPoints {
			out = append(out, t)
		}
	}
	return out
}

func clip(s string) string { return clipTo(strings.TrimSpace(s), maxPointText) }

func clipTo(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + " …"
	}
	return s
}

func fold(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }

// String, öneriyi kontrolcüye verilecek biçimde yazar.
func (p *Proposal) String() string {
	var b strings.Builder
	for _, t := range p.Points {
		fmt.Fprintf(&b, "point: %s\n", t)
	}
	for _, d := range p.Decisions {
		fmt.Fprintf(&b, "decision %s, %s: %s (reason: %s)\n", d.ID, d.Topic, d.Decision, clip(d.Reason))
	}
	for _, t := range p.Questions {
		fmt.Fprintf(&b, "question to the user: %s\n", t)
	}
	return b.String()
}
