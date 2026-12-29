package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/syhgorath/agatha/internal/agent"
	"github.com/syhgorath/agatha/internal/engine"
	"github.com/syhgorath/agatha/internal/events"
	"github.com/syhgorath/agatha/internal/events/types"
	gitpkg "github.com/syhgorath/agatha/internal/git"
	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/planner"
	"github.com/syhgorath/agatha/internal/proc"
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
	cmd, rest, code := parseCommand(fl, args, map[string][2]int{"new": {1, 99}, "show": {}, "list": {}, "edit": {2, 99}, "remove": {1, 1}, "role": {2, 2}, "card": {1, 1}, "approve": {0, 99}, "run": {}, "done": {1, 1}})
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

	switch cmd {
	case "new":
		return planNew(ctx, common, svc, root, strings.Join(rest, " "), env)
	case "list":
		plans, err := svc.store.ListPlans(ctx, root)
		if err != nil {
			return fail(err)
		}
		for _, r := range plans {
			done := 0
			for _, n := range r.Plan.Leaves() {
				if n.Status == planner.Done {
					done++
				}
			}
			fmt.Fprintf(env.stdout, "%s  %s  %d/%d bitti  %s\n", r.ID, r.CreatedAt.Local().Format("2006-01-02 15:04"), done, len(r.Plan.Leaves()), tui.Visible(oneLine(r.Plan.Request)))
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
	running := rec.OwnerPID != 0 && proc.Alive(rec.OwnerPID, rec.OwnerStarted)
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
	if running {
		return fail(fmt.Errorf("plan %s şu anda başka bir süreçte çalışıyor (pid %d)", rec.ID, rec.OwnerPID))
	}
	rec.OwnerPID, rec.OwnerStarted = 0, ""
	rec.Plan.Requeue(cmd == "run") // çökmüş bir koşudan BUILDING kalmış olabilir

	switch cmd {
	case "edit":
		var indirect []*planner.Node
		if indirect, err = rec.Plan.Edit(rest[0], strings.Join(rest[1:], " "), *deep); err == nil && len(indirect) > 0 {
			names := make([]string, len(indirect))
			for i, n := range indirect {
				names[i] = n.ID
			}
			fmt.Fprintf(env.stderr, "dolaylı etkilenen görevler değişmedi: %s (onları da yeniden yaptırmak için edit --deep)\n", strings.Join(names, ", "))
		}
	case "remove":
		err = rec.Plan.Remove(rest[0])
	case "role":
		err = rec.Plan.SetRole(rest[0], rest[1])
	case "approve":
		_, err = rec.Plan.Approve(rest...)
	case "done":
		n := rec.Plan.Node(rest[0])
		if n == nil || n.Kind != planner.Leaf {
			return fail(fmt.Errorf("planda %q görevi yok", rest[0]))
		}
		n.Status, n.Note, n.Feedback, n.Rejections = planner.Done, "elle bitmiş sayıldı", nil, 0
	case "run":
		return planRun(ctx, common, svc, logOut, rec, env)
	}
	if err == nil {
		err = svc.store.SavePlan(ctx, rec)
	}
	if err != nil {
		return fail(err)
	}
	printPlan(env.stdout, rec)
	return 0
}

func planNew(ctx context.Context, common *commonFlags, svc *services, root, request string, env runEnv) int {
	bus := events.NewBus()
	subscribeLogs(bus, svc.logger)
	o := common.options(svc)
	o.SessionID, o.Workspace, o.ReadOnly, o.NoSubAgents, o.Bus = newSessionID(), root, true, true, bus
	o.Tag = cmp.Or(o.Tag, llm.TagArchitecture)
	sess, err := agent.Build(ctx, o)
	if err != nil {
		svc.logger.Error(err.Error())
		return 1
	}
	defer sess.Close()
	p, _, err := sess.Engine.DraftPlan(ctx, request)
	if err != nil {
		svc.logger.Error("plan yazılamadı", "err", err)
		return 1
	}
	rec, err := svc.store.CreatePlan(ctx, root, p)
	if err != nil {
		svc.logger.Error("plan kaydedilemedi", "err", err)
		return 1
	}
	printPlan(env.stdout, rec)
	fmt.Fprintln(env.stderr, "\nHiçbir şey çalıştırılmadı. Planı beğendiysen: agentd plan approve, sonra: agentd plan run")
	return 0
}

func planRun(ctx context.Context, common *commonFlags, svc *services, logOut *heldWriter, rec *store.PlanRecord, env runEnv) int {
	if len(rec.Plan.Ready()) == 0 {
		printPlan(env.stdout, rec)
		fmt.Fprintln(env.stderr, "\nçalıştırılacak görev yok; onay bekleyenler için: agentd plan approve")
		return 1
	}
	if slices.ContainsFunc(rec.Plan.Leaves(), func(n *planner.Node) bool { return (n.Writes || n.Role == planner.DevOps) && n.Status != planner.Done }) {
		if _, err := gitpkg.New(ctx, rec.Workspace, ""); err != nil {
			svc.logger.Error("dosya değiştiren ya da test çalıştıran görevler ayrı bir kopyada çalışır; bunun için workspace bir git deposunda olmalı (git init)", "err", err)
			return 1
		}
	}
	var approver security.Approver = security.DenyAll{}
	if env.interactive {
		cli := newCLIApprover(env.stdin, env.stderr)
		cli.hold = logOut.hold
		approver = cli
	} else {
		svc.logger.Warn("stdin bir terminal değil; onay gerektiren her işlem reddedilecek")
	}
	bus := events.NewBus()
	subscribeLogs(bus, svc.logger)
	bus.Subscribe(types.KindNodeStatusChanged, func(_ context.Context, ev types.Envelope) error {
		p := ev.Payload.(types.NodeStatusChanged)
		attrs := []any{"id", p.Node, "başlık", p.Title, "durum", p.To}
		if p.Note != "" {
			attrs = append(attrs, "not", p.Note)
		}
		svc.logger.Info("görev", attrs...)
		return nil
	})

	o := common.options(svc)
	o.SessionID, o.Workspace, o.NoSubAgents, o.Approver, o.Bus = newSessionID(), rec.Workspace, false, approver, bus
	sess, err := agent.Build(ctx, o)
	if err != nil {
		svc.logger.Error(err.Error())
		return 1
	}
	defer sess.Close()

	// Planı bu süreç adına sahiplen; aynı anda okuyan ikinci bir koşu burada düşer.
	rec.OwnerPID = os.Getpid()
	rec.OwnerStarted, _ = proc.StartTime(rec.OwnerPID)
	if err := svc.store.SavePlan(ctx, rec); err != nil {
		svc.logger.Error("plan başlatılamadı", "err", err)
		return 1
	}
	_, runErr := sess.Engine.RunPlan(ctx, rec.Plan, func(ctx context.Context) error { return svc.store.SavePlan(ctx, rec) })
	rec.OwnerPID, rec.OwnerStarted = 0, ""
	if err := svc.store.SavePlan(context.WithoutCancel(ctx), rec); err != nil {
		svc.logger.Error("plan kaydedilemedi", "err", err)
	}

	printPlan(env.stdout, rec)
	unfinished := 0
	for _, n := range rec.Plan.Leaves() {
		if n.Status != planner.Done {
			unfinished++
		}
	}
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
				rec.ID, 2*o.SubAgentTokens, max(2*o.TokenBudget, 0))
		}
		return 1
	}
	if rec.Plan.NeedsCombinedTest() {
		fmt.Fprintln(env.stderr, "\n⚠ Görevler ayrı ayrı test edildi; birleşik hali test edilmedi. Projenin tüm testlerini bir kez çalıştır.")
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

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
