package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/syhgorath/agatha/internal/council"
	"github.com/syhgorath/agatha/internal/events"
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
	cmd, rest, code := parseCommand(fl, args, withCommands(councilArgs, map[string][2]int{"new": {1, 99}, "say": {1, 99}, "show": {}, "list": {}, "lock": {}}))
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
	redactAll(svc, rest)
	bus := events.NewBus()
	subscribeLogs(bus, svc.logger)
	j := &job{common: common, svc: svc, root: root, bus: bus, logger: svc.logger, id: newSessionID(),
		step: func(text string) { svc.logger.Info("konsey", "adım", text) }}

	switch cmd {
	case "new":
		rec, err := j.newCouncil(ctx, strings.Join(rest, " "))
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
		if cmd, rest, err = councilIntent(s, message); err != nil {
			return fail(err)
		}
		if cmd == "say" {
			if err := j.talk(ctx, s, message); err != nil {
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
		plan, err := j.lock(ctx, rec)
		if err != nil {
			return fail(err)
		}
		printPlan(env.stdout, plan)
		fmt.Fprintln(env.stderr, "\nKonsey kilitlendi. Hiçbir görev çalıştırılmadı. Planı beğendiysen: agentd plan approve, sonra: agentd plan run")
		return 0
	}
	if err := changeCouncil(ctx, svc.store, rec, cmd, rest); err != nil {
		return fail(err)
	}
	printLedger(env.stdout, rec)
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
