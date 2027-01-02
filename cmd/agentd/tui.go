package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/syhgorath/agatha/internal/agent"
	"github.com/syhgorath/agatha/internal/engine"
	"github.com/syhgorath/agatha/internal/events"
	"github.com/syhgorath/agatha/internal/tui"
)

const tuiUsage = `Kullanım: agentd tui [bayraklar] ["<istek>"]

Bölünmüş ekran: solda sohbet, sağda ajanın çalıştırdığı komutların canlı
çıktısı, altta onay kartı. Aynı konuşmada art arda istek yazabilirsin.

  Enter       isteği gönder ya da kartı yanıtla (a, d, s, e ... yazıp Enter)
  Tab         sohbet ile terminal arasında geç
  PgUp/PgDn   kaydır (kart açıkken kartı)
  /hedef      kalıcı hedefi göster; "/hedef go test ./..." koyar, "/hedef kapat" kaldırır
  Ctrl-C      çalışan isteği durdur; boştayken çık

Bayraklar:
`

// runTUI, tek bir oturumu bölünmüş ekranda yürütür (Faz 4e).
func runTUI(ctx context.Context, args []string, env runEnv) int {
	fl := flag.NewFlagSet("agentd tui", flag.ContinueOnError)
	fl.SetOutput(env.stderr)
	fl.Usage = func() {
		fmt.Fprint(env.stderr, tuiUsage)
		fl.PrintDefaults()
	}
	common := addCommonFlags(fl)
	workspace := fl.String("workspace", ".", "çalışma dizini (workspace root)")
	maxSteps := fl.Int("max-steps", 0, "istek başına en fazla model çağrısı; 0: 15, dosyalar değişmeye devam ettikçe 45 adıma kadar uzar")
	readOnly := fl.Bool("read-only", false, "yalnızca okuma araçları (edit_file ve bash_exec kapalı)")
	goal := fl.String("goal", "", "kalıcı hedef: istek bu komut geçmeden bitmez, ör. \"go test ./...\" (onay sorulmadan çalışır)")
	resumeID := fl.String("resume", "", "kesilmiş (paused/failed) oturumu sürdür")
	if err := fl.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	in, inOK := env.stdin.(*os.File)
	out, outOK := env.stdout.(*os.File)
	if !inOK || !outOK || !isTerminal(in) || !isTerminal(out) || os.Getenv("TERM") == "dumb" {
		fmt.Fprintln(env.stderr, `agentd tui bir terminalde çalışır; burada agentd "<istek>" kullanın`)
		return 2
	}
	svc, code := common.open(ctx, env.stderr)
	if svc == nil {
		return code
	}
	defer svc.Close()
	resume, code := common.loadResume(ctx, svc, fl, *resumeID, workspace, readOnly, goal)
	if code != 0 {
		return code
	}

	hub := tui.NewHub(defaultApprovalWarn, defaultApprovalTimeout)
	svc.logger = hub.Logger() // bundan sonra stderr'e yazmak ekranı bozar
	bus := events.NewBus()
	hub.Subscribe(bus)
	o := common.options(svc)
	o.SessionID, o.Workspace, o.MaxSteps, o.ReadOnly = newSessionID(), *workspace, *maxSteps, *readOnly
	o.Approver, o.Bus, o.Terminal, o.Goal = hub, bus, hub.Terminal, *goal
	if resume != nil {
		o.SessionID = resume.ID
	}
	sess, err := agent.Build(ctx, o)
	if err != nil {
		fmt.Fprintln(env.stderr, err)
		return 1
	}
	defer sess.Close()

	first := strings.TrimSpace(strings.Join(fl.Args(), " "))
	if resume != nil {
		hub.Note("Oturum " + resume.ID + " yüklendi; yazdığın ek talimatla sürer.")
	}
	run := func(ctx context.Context, prompt string) (string, string, error) {
		if cmd, ok := strings.CutPrefix(prompt, "/hedef"); ok && (cmd == "" || cmd[0] == ' ') {
			answer, err := goalCommand(sess.Engine, strings.TrimSpace(cmd))
			return answer, "", err
		}
		var res *engine.Result
		var err error
		if resume != nil {
			history := resume.Messages
			resume = nil
			res, err = sess.Engine.Resume(ctx, history, prompt)
		} else {
			res, err = sess.Engine.Continue(ctx, prompt)
		}
		return res.Answer, res.Warning, err
	}
	title := fmt.Sprintf("Agatha · %s · %s", *common.model, filepath.Base(sess.Workspace))
	if *readOnly {
		title += " · salt okunur"
	}
	if err := tui.Run(ctx, tui.Options{In: in, Out: out, Hub: hub, Run: run, Title: title, First: first, NoColor: os.Getenv("NO_COLOR") != ""}); err != nil {
		fmt.Fprintln(env.stderr, err)
		return 1
	}
	fmt.Fprintf(env.stderr, "Oturum %s kapandı. Yarıda kaldıysa: agentd tui --resume %s\n", o.SessionID, o.SessionID)
	return 0
}

// goalCommand, kokpitteki /hedef satırını işler; modele gitmez.
func goalCommand(eng *engine.Engine, arg string) (string, error) {
	switch arg {
	case "":
		if g := eng.Goal(); g != "" {
			return "Hedef: `" + g + "`", nil
		}
		return "Hedef yok. Koymak için: /hedef go test ./...", nil
	case "kapat":
		return "Hedef kaldırıldı.", eng.SetGoal("")
	}
	if err := eng.SetGoal(arg); err != nil {
		return "", err
	}
	return "Hedef kondu: `" + arg + "`. Sonraki istek bu komut geçmeden bitmez; komut onay sorulmadan çalışır.", nil
}
