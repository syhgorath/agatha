package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"

	"github.com/syhgorath/agatha/internal/daemon"
	"github.com/syhgorath/agatha/internal/engine"
	"github.com/syhgorath/agatha/internal/events"
	"github.com/syhgorath/agatha/internal/events/types"
	"github.com/syhgorath/agatha/internal/planner"
	"github.com/syhgorath/agatha/internal/security"
	"github.com/syhgorath/agatha/internal/store"
	"github.com/syhgorath/agatha/internal/tui"
)

const planUsage = `Kullanım: agentd plan [bayraklar] <komut>
  new "<istek>"             isteği görevlere böl (hiçbir şeyi değiştirmez)
  show                      planı göster
  list                      bu workspace'in planları
  edit <id> "<açıklama>"    hedefi (root), modülü (m1) ya da görevi (t1) değiştir
  remove <id>               görevi plandan çıkar
  role <id> <rol>           görevi başka bir role ver (architect, researcher, backend,
                            frontend, reviewer, devops, writer)
  chat <id> "<mesaj>"       yalnızca bu görev üzerine konuş; görev metni önerebilir
  accept <id>               sohbette önerilen görev metnini uygula
  ref <id> <kaynak>         göreve kaynak ekle: web adresi, proje dosyası ya da metin;
                            işi yapan ajana kısa bir özeti verilir
  unref <id> <r1>           kaynağı çıkar
  card <id>                 görevin kartını ve ona gelen kartları JSON olarak yaz
  approve [<id> ...]        onay bekleyen görevleri onayla (id yoksa hepsini)
  run                       onaylanmış görevleri çalıştır (başarısızlar yeniden denenir)
  done <id>                 görevi elle bitmiş say

--plan verilmezse en yeni plan kullanılır.

Bayraklar:
`

// runPlan, bir isteği görevlere bölüp onaylanan görevleri çalıştıran komuttur (Faz 4c).
func runPlan(ctx context.Context, args []string, env runEnv) int {
	fl := flag.NewFlagSet("agentd plan", flag.ContinueOnError)
	fl.SetOutput(env.stderr)
	fl.Usage = func() {
		fmt.Fprint(env.stderr, planUsage)
		fl.PrintDefaults()
	}
	common := addCommonFlags(fl)
	workspace := fl.String("workspace", ".", "çalışma dizini (workspace root)")
	planID := fl.String("plan", "", "plan kimliği (boş: en yeni plan)")
	deep := fl.Bool("deep", false, "edit: dolaylı etkilenen görevleri de STALE yap")
	cmd, rest, code := parseCommand(fl, args, withCommands(planArgs, map[string][2]int{"new": {1, 99}, "show": {}, "list": {}, "card": {1, 1}, "run": {}, "chat": {2, 99}, "ref": {2, 99}}))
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
		fmt.Fprintln(env.stderr, "planlar veritabanında tutulur; --db boş olamaz")
		return 2
	}
	logOut := &heldWriter{w: env.stderr}
	svc, code := common.open(ctx, logOut)
	if svc == nil {
		return code
	}
	defer svc.Close()
	redactAll(svc, rest)
	bus := events.NewBus()
	subscribeLogs(bus, svc.logger)
	j := &job{common: common, svc: svc, root: root, bus: bus, logger: svc.logger, id: newSessionID()}

	switch cmd {
	case "new":
		rec, err := j.newPlan(ctx, strings.Join(rest, " "))
		if err != nil {
			svc.logger.Error(err.Error())
			return 1
		}
		printPlan(env.stdout, rec)
		fmt.Fprintln(env.stderr, "\nHiçbir şey çalıştırılmadı. Planı beğendiysen: agentd plan approve, sonra: agentd plan run")
		return 0
	case "list":
		plans, err := svc.store.ListPlans(ctx, root)
		if err != nil {
			return fail(err)
		}
		for _, r := range plans {
			fmt.Fprintf(env.stdout, "%s  %s  %d/%d bitti  %s\n", r.ID, r.CreatedAt.Local().Format("2006-01-02 15:04"), doneTasks(r.Plan), len(r.Plan.Leaves()), tui.Visible(oneLine(r.Plan.Request)))
		}
		if len(plans) == 0 {
			fmt.Fprintln(env.stdout, "bu workspace için plan yok")
		}
		return 0
	}

	rec, err := svc.store.LoadPlan(ctx, root, *planID)
	if err != nil {
		return fail(err)
	}
	if cmd == "show" {
		printPlan(env.stdout, rec)
		return 0
	}
	if cmd == "card" {
		card, err := rec.Plan.Card(rec.ID, rest[0])
		if err != nil {
			return fail(err)
		}
		enc := json.NewEncoder(env.stdout)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(card); err != nil {
			return fail(err)
		}
		return 0
	}
	if cmd == "chat" || cmd == "ref" {
		return planTask(ctx, j, rec, cmd, rest[0], strings.Join(rest[1:], " "), env)
	}
	if cmd == "run" {
		return planRun(ctx, j, logOut, rec, env)
	}
	note, err := changePlan(ctx, svc.store, rec, cmd, *deep, rest)
	if err != nil {
		return fail(err)
	}
	if note != "" {
		fmt.Fprintln(env.stderr, note+" (onları da yeniden yaptırmak için edit --deep)")
	}
	printPlan(env.stdout, rec)
	return 0
}

// planTask, tek bir görev üzerinde modelle konuşur ya da ona kaynak ekler.
func planTask(ctx context.Context, j *job, rec *store.PlanRecord, cmd, node, text string, env runEnv) int {
	j.step = func(t string) { j.logger.Info(t) }
	op := map[string]string{"chat": daemon.OpPlanChat, "ref": daemon.OpPlanRef}[cmd]
	b, err := j.taskRunner(ctx, op, rec.ID, node, text)
	if err != nil {
		fmt.Fprintln(env.stderr, err)
		return 1
	}
	res, err := b.Run(ctx, "")
	if err != nil {
		j.logger.Error(err.Error())
		return 1
	}
	fmt.Fprintln(env.stdout, visibleLines(res.Answer))
	if res.Warning != "" {
		fmt.Fprintln(env.stderr, "⚠ "+res.Warning)
		return 1
	}
	rec, err = j.svc.store.LoadPlan(ctx, j.root, rec.ID)
	if err != nil {
		fmt.Fprintln(env.stderr, err)
		return 1
	}
	n := rec.Plan.Node(node)
	if cmd == "ref" {
		printLeaf(env.stdout, rec.Plan, n)
	} else if t := n.Chat[len(n.Chat)-1]; t.Description != "" {
		fmt.Fprintf(env.stdout, "\nÖnerilen görev metni:\n%s\n", visibleLines(t.Description))
		for _, d := range t.DoneWhen {
			fmt.Fprintf(env.stdout, "bitti sayılır: %s\n", tui.Visible(oneLine(d)))
		}
		fmt.Fprintf(env.stderr, "\nUygulamak için: agentd plan accept %s --plan %s\n", node, rec.ID)
	}
	return 0
}

func planRun(ctx context.Context, j *job, logOut *heldWriter, rec *store.PlanRecord, env runEnv) int {
	svc := j.svc
	if err := runnable(ctx, rec); errors.Is(err, errNothingReady) {
		printPlan(env.stdout, rec)
		fmt.Fprintf(env.stderr, "\n%v: agentd plan approve\n", err)
		return 1
	} else if err != nil {
		fmt.Fprintln(env.stderr, err)
		return 1
	}
	j.approver = security.DenyAll{}
	if env.interactive {
		cli := newCLIApprover(env.stdin, env.stderr)
		cli.hold = logOut.hold
		j.approver = cli
	} else {
		svc.logger.Warn("stdin bir terminal değil; onay gerektiren her işlem reddedilecek")
	}
	j.bus.Subscribe(types.KindNodeStatusChanged, func(_ context.Context, ev types.Envelope) error {
		p := ev.Payload.(types.NodeStatusChanged)
		attrs := []any{"id", p.Node, "başlık", p.Title, "durum", p.To}
		if p.Note != "" {
			attrs = append(attrs, "not", p.Note)
		}
		svc.logger.Info("görev", attrs...)
		return nil
	})

	unfinished, runErr := j.runPlan(ctx, rec)
	printPlan(env.stdout, rec)
	switch {
	case errors.Is(runErr, security.ErrApprovalTimeout):
		svc.logger.Warn("plan onay beklerken duraklatıldı", "sürdürmek için", "agentd plan run --plan "+rec.ID)
		return exitPaused
	case errors.Is(runErr, engine.ErrTokenBudget):
		svc.logger.Error("token bütçesi yetmedi", "sürdürmek için", "agentd plan run --plan "+rec.ID+" (gerekirse --token-budget ile)")
		return 1
	case runErr != nil:
		svc.logger.Error("plan durdu", "err", runErr)
		return 1
	case unfinished > 0:
		fmt.Fprintf(env.stderr, "\n%d görev bitmedi\n", unfinished)
		failed := func(why error) func(*planner.Node) bool {
			return func(n *planner.Node) bool { return n.Status == planner.Failed && strings.Contains(n.Note, why.Error()) }
		}
		if slices.ContainsFunc(rec.Plan.Leaves(), failed(engine.ErrNoProgress)) {
			fmt.Fprintln(env.stderr, "Model aynı dosyada takılıp ilerleyemedi; sınırı yükseltmek büyük olasılıkla işe yaramaz. Görevi daha küçük ve açık yaz (agentd plan edit) ya da başka bir model dene (--model ya da --strong-model).")
		} else if slices.ContainsFunc(rec.Plan.Leaves(), failed(engine.ErrTokenBudget)) {
			fmt.Fprintf(env.stderr, "Token sınırına takılan görev var: görevi küçült ya da sınırı yükselt, ör. agentd plan run --plan %s --subagent-tokens %d --token-budget %d\n",
				rec.ID, 2**j.common.subAgentTokens, 2*j.common.budget(j.svc.strong))
		}
		return 1
	}
	if rec.Plan.NeedsCombinedTest() {
		fmt.Fprintln(env.stderr, "\n⚠ "+msgCombinedTest)
	}
	return 0
}

// printPlan, planı ağaç olarak yazar. Metinler modelden geldiği için
// terminali etkileyen karakterler görünür hale getirilir.
func printPlan(w io.Writer, r *store.PlanRecord) {
	p := r.Plan
	fmt.Fprintf(w, "Plan %s: %s\n", r.ID, tui.Visible(oneLine(p.Request)))
	for _, n := range p.Nodes {
		switch n.Kind {
		case planner.Root:
			fmt.Fprintf(w, "Hedef (%s): %s\n", n.ID, tui.Visible(oneLine(n.Description)))
		case planner.Branch:
			fmt.Fprintf(w, "\n%s (%s)", tui.Visible(oneLine(n.Title)), n.ID)
			if n.Description != "" {
				fmt.Fprintf(w, ": %s", tui.Visible(oneLine(n.Description)))
			}
			fmt.Fprintln(w)
			for _, l := range p.Leaves() {
				if l.Parent == n.ID {
					printLeaf(w, p, l)
				}
			}
		}
	}
}

func printLeaf(w io.Writer, p *planner.Plan, n *planner.Node) {
	status := string(n.Status)
	if wait := p.Waiting(n); n.Status == planner.Locked && len(wait) > 0 {
		status += ", bekliyor: " + strings.Join(wait, ", ")
	}
	kind := "okur"
	if n.Writes {
		kind = "dosya değiştirir"
	}
	if n.Role != "" {
		kind = string(n.Role) + ", " + kind
	}
	fmt.Fprintf(w, "  [%s] %s: %s (%s)\n", status, n.ID, tui.Visible(oneLine(n.Title)), kind)
	line := func(label, text string) {
		if text = oneLine(text); text != "" {
			fmt.Fprintf(w, "       %s%s\n", label, tui.Visible(text))
		}
	}
	line("", n.Description)
	line("bitti sayılır: ", strings.Join(n.DoneWhen, "; "))
	line("bağlı: ", strings.Join(n.DependsOn, ", "))
	for _, r := range n.References {
		line("kaynak "+r.ID+": ", r.Source)
		for _, d := range r.Digest {
			line("  · ", d)
		}
		line("  ⚠ ", r.Note)
	}
	line("⚠ ", n.Note)
	for _, f := range n.Feedback {
		line("↺ ", f)
	}
	if n.Status == planner.Done || n.Status == planner.Stale || n.Status == planner.Failed {
		for _, s := range n.Result {
			line("→ ", s)
		}
		line("dosyalar: ", strings.Join(n.Files, ", "))
	}
}

// visibleLines, tui.Visible'ın satır sonlarını koruyan halidir.
func visibleLines(s string) string {
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = tui.Visible(lines[i])
	}
	return strings.Join(lines, "\n")
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
