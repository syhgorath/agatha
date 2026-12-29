package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/syhgorath/agatha/internal/agent"
	"github.com/syhgorath/agatha/internal/council"
	"github.com/syhgorath/agatha/internal/engine"
	"github.com/syhgorath/agatha/internal/events"
	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/store"
	"github.com/syhgorath/agatha/internal/tui"
)

const councilUsage = `Kullanım: agentd council [bayraklar] <komut>
  new "<konu>"              konseyi topla: araştırmacı önerir, kontrolcü riskleri arar
  say "<mesaj>"             tartışmaya katıl, yeni bir tur başlat (en fazla 6 tur)
                            "k1 ve k2 onaylıyorum" ve "planı kilitle" de anlaşılır
  show                      turları ve karar defterini göster
  list                      bu workspace'in konseyleri
  decide <id> ...           önerilen kararları onayla
  amend <id> "<metin>"      kararı kendi metninle kesinleştir
  reject <id> ["<neden>"]   kararı reddet
  lock                      planı kilitle: onaylı kararlardan görev planı yazdır

Konsey projeyi yalnızca okur. --council verilmezse en yeni konsey kullanılır.

Bayraklar:
`

// runCouncil, kod yazılmadan önce bir konunun tartışıldığı ve kararların
// kullanıcının onayıyla kesinleştiği komuttur (Faz 4d).
func runCouncil(ctx context.Context, args []string, env runEnv) int {
	fl := flag.NewFlagSet("agentd council", flag.ContinueOnError)
	fl.SetOutput(env.stderr)
	fl.Usage = func() {
		fmt.Fprint(env.stderr, councilUsage)
		fl.PrintDefaults()
	}
	common := addCommonFlags(fl)
	workspace := fl.String("workspace", ".", "çalışma dizini (workspace root)")
	councilID := fl.String("council", "", "konsey kimliği (boş: en yeni konsey)")
	cmd, rest, code := parseCommand(fl, args, map[string][2]int{"new": {1, 99}, "say": {1, 99}, "show": {}, "list": {}, "decide": {1, 99}, "amend": {2, 99}, "reject": {1, 99}, "lock": {}})
	if cmd == "" {
		return code
	}
	fail := func(err error) int {
		fmt.Fprintln(env.stderr, err)
		return 1
	}
	root, err := filepath.Abs(*workspace)
	if err != nil {
		return fail(err)
	}
	if *common.dbPath == "" {
		fmt.Fprintln(env.stderr, "konsey veritabanında tutulur; --db boş olamaz")
		return 2
	}
	svc, code := common.open(ctx, env.stderr)
	if svc == nil {
		return code
	}
	defer svc.Close()
	// Kullanıcının yazdıkları da veritabanına ve modele gider.
	secrets := agent.NewRedactor(svc.apiKey, svc.strong)
	for i := range rest {
		rest[i], _ = secrets.Redact(rest[i])
	}
	c := &councilRun{common: common, svc: svc, root: root, env: env}

	switch cmd {
	case "new":
		s := &council.Session{Topic: strings.TrimSpace(strings.Join(rest, " "))}
		if err := c.round(ctx, s, ""); err != nil {
			return fail(err)
		}
		rec, err := svc.store.CreateCouncil(ctx, root, s)
		if err != nil {
			return fail(err)
		}
		printRound(env.stdout, rec)
		printLedger(env.stdout, rec)
		fmt.Fprintln(env.stderr, "\nSıradaki: agentd council say \"…\" | decide <id> | reject <id> | lock")
		return 0
	case "list":
		list, err := svc.store.ListCouncils(ctx, root)
		if err != nil {
			return fail(err)
		}
		for _, r := range list {
			state := fmt.Sprintf("%d tur", len(r.Session.Rounds))
			if r.Session.PlanID != "" {
				state = "kilitli, plan " + r.Session.PlanID
			}
			fmt.Fprintf(env.stdout, "%s  %s  %s  %s\n", r.ID, r.CreatedAt.Local().Format("2006-01-02 15:04"), state, tui.Visible(oneLine(r.Session.Topic)))
		}
		if len(list) == 0 {
			fmt.Fprintln(env.stdout, "bu workspace için konsey yok")
		}
		return 0
	}

	rec, err := svc.store.LoadCouncil(ctx, root, *councilID)
	if err != nil {
		return fail(err)
	}
	s := rec.Session
	if cmd == "say" {
		message := strings.Join(rest, " ")
		switch in := council.ParseIntent(message); in.Kind {
		case council.Lock:
			cmd = "lock"
		case council.Approve:
			open := s.Open()
			switch {
			case len(in.IDs) > 0:
				cmd, rest = "decide", in.IDs
			case len(open) == 0:
				return fail(errors.New("onay bekleyen karar yok"))
			case in.All || len(open) == 1:
				cmd, rest = "decide", open
			default:
				return fail(fmt.Errorf("hangi kararı onaylıyorsun? Açık olanlar: %s (örnek: agentd council decide %s)", strings.Join(open, ", "), open[0]))
			}
		default:
			if err := c.round(ctx, s, message); err != nil {
				return fail(err)
			}
			if err := svc.store.SaveCouncil(ctx, rec); err != nil {
				return fail(err)
			}
			printRound(env.stdout, rec)
			printLedger(env.stdout, rec)
			return 0
		}
	}

	switch cmd {
	case "show":
		fmt.Fprintf(env.stdout, "Konsey %s: %s\n", rec.ID, tui.Visible(oneLine(s.Topic)))
		for i := range s.Rounds {
			printRoundN(env.stdout, s, i)
		}
		printLedger(env.stdout, rec)
		return 0
	case "lock":
		return c.lock(ctx, rec)
	case "decide":
		err = s.Decide(time.Now(), rest...)
	case "amend":
		err = s.Amend(time.Now(), rest[0], strings.Join(rest[1:], " "))
	case "reject":
		err = s.Reject(rest[0], strings.Join(rest[1:], " "))
	}
	if err == nil {
		err = svc.store.SaveCouncil(ctx, rec)
	}
	if err != nil {
		return fail(err)
	}
	printLedger(env.stdout, rec)
	return 0
}

type councilRun struct {
	common *commonFlags
	svc    *services
	root   string
	env    runEnv
}

// withEngine, tek bir konuşmacı için temiz bağlamlı, salt okunur bir oturum
// açar. MCP araçları kapalıdır: konsey yalnızca projeyi okur.
func (c *councilRun) withEngine(ctx context.Context, fn func(*engine.Engine) error) error {
	bus := events.NewBus()
	subscribeLogs(bus, c.svc.logger)
	o := c.common.options(c.svc)
	o.SessionID, o.Workspace, o.ReadOnly, o.NoSubAgents, o.Bus, o.MCP = newSessionID(), c.root, true, true, bus, nil
	o.Tag = cmp.Or(o.Tag, llm.TagArchitecture)
	sess, err := agent.Build(ctx, o)
	if err != nil {
		return err
	}
	defer sess.Close()
	return fn(sess.Engine)
}

// round, bir tur konuşturur: önce araştırmacı, sonra kontrolcü. Biri
// kullanılabilir bir cevap yazmazsa oturum değişmez.
func (c *councilRun) round(ctx context.Context, s *council.Session, user string) error {
	if err := s.CanTalk(); err != nil {
		return err
	}
	var p *council.Proposal
	var r *council.Review
	c.svc.logger.Info("konsey", "tur", len(s.Rounds)+1, "konuşan", "araştırmacı")
	if err := c.withEngine(ctx, func(e *engine.Engine) (err error) {
		p, err = e.CouncilPropose(ctx, s, user)
		return err
	}); err != nil {
		return fmt.Errorf("araştırmacı turu tamamlayamadı, hiçbir şey kaydedilmedi: %w", err)
	}
	c.svc.logger.Info("konsey", "tur", len(s.Rounds)+1, "konuşan", "kontrolcü")
	if err := c.withEngine(ctx, func(e *engine.Engine) (err error) {
		r, err = e.CouncilReview(ctx, s, user, p)
		return err
	}); err != nil {
		return fmt.Errorf("kontrolcü turu tamamlayamadı, hiçbir şey kaydedilmedi: %w", err)
	}
	return s.AddRound(user, p, r)
}

// lock, onaylı kararlardan görev planı yazdırır ve konseyi kapatır. Plan
// onay bekler: görevler ancak "agentd plan approve" ve "run" ile çalışır.
func (c *councilRun) lock(ctx context.Context, rec *store.CouncilRecord) int {
	s := rec.Session
	fail := func(err error) int {
		fmt.Fprintln(c.env.stderr, err)
		return 1
	}
	if err := s.CanLock(); err != nil {
		return fail(err)
	}
	c.svc.logger.Info("konsey", "adım", "onaylı kararlardan plan yazılıyor")
	var plan *store.PlanRecord
	err := c.withEngine(ctx, func(e *engine.Engine) error {
		p, _, err := e.DraftPlan(ctx, s.Request())
		if err != nil {
			return err
		}
		p.Request = s.Topic
		if err := p.ApplyRules(s.Rules()); err != nil {
			return err
		}
		plan, err = c.svc.store.LockCouncil(ctx, rec, p)
		return err
	})
	if err != nil {
		return fail(fmt.Errorf("plan kilitlenmedi, konsey açık kaldı: %w", err))
	}
	printPlan(c.env.stdout, plan)
	fmt.Fprintln(c.env.stderr, "\nKonsey kilitlendi. Hiçbir görev çalıştırılmadı. Planı beğendiysen: agentd plan approve, sonra: agentd plan run")
	return 0
}

func printRound(w io.Writer, r *store.CouncilRecord) {
	fmt.Fprintf(w, "Konsey %s: %s\n", r.ID, tui.Visible(oneLine(r.Session.Topic)))
	printRoundN(w, r.Session, len(r.Session.Rounds)-1)
}

func printRoundN(w io.Writer, s *council.Session, i int) {
	r := s.Rounds[i]
	fmt.Fprintf(w, "\nTur %d/%d\n", i+1, council.MaxRounds)
	list := func(head string, items []string) {
		if len(items) == 0 {
			return
		}
		fmt.Fprintln(w, "  "+head)
		for _, t := range items {
			fmt.Fprintf(w, "    - %s\n", tui.Visible(oneLine(t)))
		}
	}
	if r.User != "" {
		list("Sen:", []string{r.User})
	}
	list("Araştırmacı:", r.Points)
	list("Araştırmacı soruyor:", r.Questions)
	list("Kontrolcü:", r.Review)
	risks := make([]string, len(r.Risks))
	for i, k := range r.Risks {
		if risks[i] = k.Scenario; k.Mitigation != "" {
			risks[i] += " → " + k.Mitigation
		}
	}
	list("Riskler:", risks)
}

func printLedger(w io.Writer, r *store.CouncilRecord) {
	fmt.Fprintln(w, "\nKarar defteri")
	names := map[council.Status]string{council.Proposed: "ÖNERİ", council.Decided: "KARAR", council.Rejected: "RET"}
	for _, d := range r.Session.Decisions {
		fmt.Fprintf(w, "  [%s] %s %s: %s\n", names[d.Status], d.ID, tui.Visible(oneLine(d.Topic)), tui.Visible(oneLine(d.Text)))
		if d.Reason != "" {
			fmt.Fprintf(w, "       neden: %s\n", tui.Visible(oneLine(d.Reason)))
		}
		if d.Note != "" {
			fmt.Fprintf(w, "       not: %s\n", tui.Visible(oneLine(d.Note)))
		}
	}
	if len(r.Session.Decisions) == 0 {
		fmt.Fprintln(w, "  (boş)")
	}
	if r.Session.PlanID != "" {
		fmt.Fprintf(w, "Kilitli: plan %s\n", r.Session.PlanID)
	}
}
