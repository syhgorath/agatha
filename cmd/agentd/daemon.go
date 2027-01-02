package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"

	"github.com/syhgorath/agatha/internal/agent"
	"github.com/syhgorath/agatha/internal/daemon"
	"github.com/syhgorath/agatha/internal/engine"
	"github.com/syhgorath/agatha/internal/events"
	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/memory"
	"github.com/syhgorath/agatha/internal/security"
	"github.com/syhgorath/agatha/internal/store"
	"github.com/syhgorath/agatha/internal/web"
)

func defaultSocket() string { return envOr("AGENTD_SOCKET_PATH", dataPath("agentd.sock")) }

// addServeFlags, serve bayraklarını ekler; agentd service aynı bayrakları
// yazdığı dosyaya koymadan önce doğrular.
func addServeFlags(fl *flag.FlagSet) (socket *string, webOn *bool, webAddr *string, common *commonFlags) {
	socket = fl.String("socket", defaultSocket(), "Unix domain socket yolu (env AGENTD_SOCKET_PATH)")
	webOn = fl.Bool("web", envOr("AGENTD_WEB_ENABLED", "") == "true", "web kokpitini de aç; adresi başlarken yazılır (env AGENTD_WEB_ENABLED=true)")
	webAddr = fl.String("web-addr", envOr("AGENTD_WEB_ADDR", web.DefaultAddr), "web kokpitinin adresi; yalnızca bu bilgisayar (env AGENTD_WEB_ADDR)")
	return socket, webOn, webAddr, addCommonFlags(fl)
}

// runServe, daemon'ı ön planda çalıştırır (systemd/launchd ile ya da bir
// terminalde). SIGINT/SIGTERM ile kapanır.
func runServe(ctx context.Context, args []string, env runEnv) int {
	fl := flag.NewFlagSet("agentd serve", flag.ContinueOnError)
	fl.SetOutput(env.stderr)
	socket, webOn, webAddr, common := addServeFlags(fl)
	// Yalnızca burada: servis dosyasında olsa daemon hemen kapanırdı.
	untilEOF := fl.Bool("until-stdin-closes", false, "stdin kapanınca dur; daemon'ı başlatan program (ör. Agatha.app) kapanırsa daemon geride kalmaz")
	if err := fl.Parse(args); err != nil {
		return 2
	}
	if *untilEOF {
		var stop context.CancelFunc
		ctx, stop = context.WithCancel(ctx)
		defer stop()
		// Başlatan program çökerse log borusu da kopar. SIGPIPE yakalanmazsa
		// ilk log satırı agentd'yi temizliğini yapmadan öldürür. Ignore
		// kullanılmaz: çalıştırılan komutlara miras kalırdı.
		signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
		go func() {
			_, _ = io.Copy(io.Discard, env.stdin)
			stop()
		}()
	}
	svc, code := common.open(ctx, env.stderr)
	if svc == nil {
		return code
	}
	defer svc.Close()
	logger, st := svc.logger, svc.store

	// Tüm oturumlar aynı sağlayıcıyı kullandığı için devre kesici paylaşılır:
	// sunucu çökükse yeni oturumlar beklemeden hata alır.
	breaker := agent.NewBreaker()
	build := func(ctx context.Context, req daemon.Message, id string, ap security.Approver, bus *events.Bus, terminal func(source, line string)) (daemon.Runner, string, func(), error) {
		if req.Op != "" {
			root, err := filepath.Abs(req.Workspace)
			if err != nil {
				return nil, "", nil, err
			}
			j := &job{common: common, svc: svc, root: root, bus: bus, logger: logger.With("session", id), id: id,
				approver: ap, model: req.Model, breaker: breaker, terminal: terminal}
			b, err := j.board(ctx, req)
			if err != nil {
				return nil, "", nil, err
			}
			return b, root, func() {}, nil
		}
		m := *common.model
		if req.Model != "" {
			m = req.Model
		}
		var resume *store.ResumeInfo
		if req.Type == daemon.TypeResume {
			if st == nil {
				return nil, "", nil, errors.New("resume requires persistent history (--db)")
			}
			ri, err := st.LoadForResume(ctx, id, otherOwnerAlive)
			if err != nil {
				return nil, "", nil, err
			}
			resume = &ri
			req.Workspace, req.ReadOnly = ri.Workspace, ri.ReadOnly
			if req.Goal == "" {
				req.Goal = ri.Goal
			}
			if req.Model == "" {
				m = ri.Model
			}
		}
		o := common.options(svc)
		o.SessionID, o.Workspace, o.Model, o.MaxSteps, o.ReadOnly = id, req.Workspace, m, req.MaxSteps, req.ReadOnly
		o.Goal = req.Goal
		o.Breaker, o.Approver, o.Bus, o.Terminal, o.Logger = breaker, ap, bus, terminal, logger.With("session", id)
		sess, err := agent.Build(ctx, o)
		if err != nil {
			return nil, "", nil, err
		}
		if resume != nil {
			return resumeRunner{sess, resume.Messages}, sess.Workspace, sess.Close, nil
		}
		return sess, sess.Workspace, sess.Close, nil
	}

	srv, err := daemon.Listen(daemon.Config{SocketPath: *socket, Build: build, Board: boardFunc(svc), Store: st, Logger: logger,
		OwnerAlive: otherOwnerAlive, Plugins: *common.pluginsDir,
		Models: func(ctx context.Context) ([]string, string, error) {
			names, err := llm.NewClient(*common.baseURL, svc.apiKey, *common.model, 0).AgentModels(ctx)
			return names, *common.model, err
		},
		Deleted: func(ids []string) {
			for _, id := range ids {
				if err := memory.RemoveLogs(*common.logDir, id); err != nil {
					logger.Warn("silinen oturumun logları kaldırılamadı", "session", id, "err", err)
				}
			}
		}})
	if err != nil {
		logger.Error("daemon başlatılamadı", "socket", *socket, "err", err)
		return 1
	}
	if *webOn {
		ui, err := web.Listen(*webAddr, *socket)
		if err != nil {
			srv.Close()
			logger.Error("web kokpiti açılamadı", "adres", *webAddr, "err", err)
			return 1
		}
		go func() {
			if err := ui.Serve(ctx); err != nil {
				logger.Error("web kokpiti durdu", "err", err)
			}
		}()
		// Adresteki anahtar JSON loglara girmesin diye logger kullanılmaz.
		fmt.Fprintf(env.stderr, "web kokpiti: %s\n", ui.URL())
	}
	pidFile := dataPath("agentd.pid")
	_ = os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600)
	defer os.Remove(pidFile)

	logger.Info("agentd daemon dinliyor", "version", Version, "socket", *socket, "model", *common.model)
	if err := srv.Serve(ctx); err != nil {
		logger.Error("daemon hatası", "err", err)
		return 1
	}
	logger.Info("agentd daemon kapandı")
	return 0
}

// resumeRunner, daemon'ın Run çağrısını kayıtlı geçmişle Resume'a çevirir;
// prompt ek talimattır.
type resumeRunner struct {
	*agent.Session
	history []llm.Message
}

func (r resumeRunner) Run(ctx context.Context, prompt string) (*engine.Result, error) {
	return r.Engine.Resume(ctx, r.history, prompt)
}

// runSubmit, isteği daemon'a gönderir ve oturumu izler.
func runSubmit(ctx context.Context, socket string, req daemon.Message, env runEnv) int {
	c, err := daemon.Dial(socket)
	if err != nil {
		fmt.Fprintln(env.stderr, err)
		return 1
	}
	defer c.Close()
	if req.Type == "" {
		req.Type = daemon.TypeStart
	}
	if err := c.Send(req); err != nil {
		fmt.Fprintln(env.stderr, err)
		return 1
	}
	m, err := c.Recv()
	if err != nil {
		fmt.Fprintln(env.stderr, err)
		return 1
	}
	if m.Type == daemon.TypeError {
		fmt.Fprintf(env.stderr, "daemon isteği reddetti (%s): %s\n", m.Code, m.Error)
		return 1
	}
	fmt.Fprintf(env.stderr, "oturum %s daemon'da başladı\n", m.SessionID)
	return follow(ctx, c, m.SessionID, env)
}

// runAttach, daemon'da çalışan bir oturuma yeniden bağlanır.
func runAttach(ctx context.Context, args []string, env runEnv) int {
	fl := flag.NewFlagSet("agentd attach", flag.ContinueOnError)
	fl.SetOutput(env.stderr)
	socket := fl.String("socket", defaultSocket(), "Unix domain socket yolu")
	if err := fl.Parse(args); err != nil || fl.NArg() != 1 {
		fmt.Fprintln(env.stderr, "Kullanım: agentd attach [--socket yol] <oturum>")
		return 2
	}
	c, err := daemon.Dial(*socket)
	if err != nil {
		fmt.Fprintln(env.stderr, err)
		return 1
	}
	defer c.Close()
	if err := c.Send(daemon.Message{Type: daemon.TypeAttach, SessionID: fl.Arg(0)}); err != nil {
		fmt.Fprintln(env.stderr, err)
		return 1
	}
	return follow(ctx, c, fl.Arg(0), env)
}

// follow, oturumun mesajlarını gösterir ve onay isteklerini terminalde sorar.
// Ctrl-C yalnızca izlemeyi bırakır; oturum daemon'da sürer.
func follow(ctx context.Context, c *daemon.Client, id string, env runEnv) int {
	// Onay kartı beklerken de okumaya devam edilir; yoksa paralel alt ajanların
	// olayları birikir ve daemon yavaş istemciyi düşürürdü.
	type received struct {
		m   daemon.Message
		err error
	}
	in := make(chan received)
	go func() {
		defer close(in)
		for {
			m, err := c.Recv()
			in <- received{m, err}
			if err != nil {
				return
			}
		}
	}()
	msgs := unbounded(in)

	var approver *cliApprover
	hinted := false
	for {
		select {
		case <-ctx.Done():
			fmt.Fprintf(env.stderr, "\nizleme bırakıldı; oturum arka planda sürüyor: agentd attach %s\n", id)
			return 130
		case r := <-msgs:
			if r.err != nil {
				fmt.Fprintln(env.stderr, r.err)
				return 1
			}
			m := r.m
			switch m.Type {
			case daemon.TypeEvent:
				printEvent(env, m)
			case daemon.TypeApprovalRequest:
				if !env.interactive {
					if !hinted {
						fmt.Fprintf(env.stderr, "onay bekleniyor; yanıt vermek için bir terminalden: agentd attach %s\n", id)
						hinted = true
					}
					continue
				}
				if approver == nil {
					approver = newCLIApprover(env.stdin, env.stderr)
					// Zaman aşımını daemon uygular; istemci süresiz bekler.
					approver.warnAfter, approver.timeout = 1<<62, 1<<62
				}
				resp, err := approver.Approve(ctx, m.Requests)
				if err != nil {
					continue // ctx iptali: döngü başında ele alınır
				}
				if err := c.Send(daemon.Message{Type: daemon.TypeApprove, SessionID: id, ApprovalID: m.ApprovalID, Responses: resp}); err != nil {
					fmt.Fprintln(env.stderr, err)
					return 1
				}
			case daemon.TypeExpiringSoon:
				fmt.Fprintln(env.stderr, "⚠ onay yakında zaman aşımına uğrayacak; oturum duraklatılacak")
			case daemon.TypeStatus:
				fmt.Fprintf(env.stderr, "oturum durumu: %s\n", m.Status)
			case daemon.TypeError:
				if m.Code == daemon.ErrCodeFailed || m.Code == daemon.ErrCodeNotFound {
					fmt.Fprintf(env.stderr, "oturum bitti (%s): %s\n", orDefault(m.Status, m.Code), m.Error)
					return 1
				}
				fmt.Fprintf(env.stderr, "daemon: %s\n", m.Error)
			case daemon.TypeResult:
				fmt.Fprintln(env.stdout, m.Answer)
				printWarning(env.stderr, m.Warning)
				return 0
			}
		}
	}
}

func printEvent(env runEnv, m daemon.Message) {
	if m.Event == nil || m.Event.Kind != "ToolCallRequested" {
		return
	}
	if p, ok := m.Event.Payload.(map[string]any); ok {
		who := "araç"
		if m.Event.TraceID != m.Event.SessionID {
			who = "alt ajan aracı"
		}
		fmt.Fprintf(env.stderr, "%s: %v %v\n", who, p["tool"], p["arguments"])
	}
}

// runSessions, oturumları listeler.
func runSessions(_ context.Context, args []string, env runEnv) int {
	fl := flag.NewFlagSet("agentd sessions", flag.ContinueOnError)
	fl.SetOutput(env.stderr)
	socket := fl.String("socket", defaultSocket(), "Unix domain socket yolu")
	if err := fl.Parse(args); err != nil {
		return 2
	}
	m, err := daemon.Request(*socket, daemon.Message{Type: daemon.TypeList})
	if err != nil {
		fmt.Fprintln(env.stderr, err)
		return 1
	}
	if len(m.Sessions) == 0 {
		fmt.Fprintln(env.stdout, "oturum yok")
		return 0
	}
	tw := tabwriter.NewWriter(env.stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "OTURUM\tDURUM\tCANLI\tONAY BEKLİYOR\tBAŞLANGIÇ\tWORKSPACE")
	for _, s := range m.Sessions {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", s.ID, s.Status, yesNo(s.Live), yesNo(s.Waiting),
			s.CreatedAt.Local().Format("2006-01-02 15:04"), s.Workspace)
	}
	tw.Flush()
	return 0
}

// runCancel, daemon'da çalışan bir oturumu iptal eder.
func runCancel(_ context.Context, args []string, env runEnv) int {
	fl := flag.NewFlagSet("agentd cancel", flag.ContinueOnError)
	fl.SetOutput(env.stderr)
	socket := fl.String("socket", defaultSocket(), "Unix domain socket yolu")
	if err := fl.Parse(args); err != nil || fl.NArg() != 1 {
		fmt.Fprintln(env.stderr, "Kullanım: agentd cancel [--socket yol] <oturum>")
		return 2
	}
	m, err := daemon.Request(*socket, daemon.Message{Type: daemon.TypeCancel, SessionID: fl.Arg(0)})
	if err == nil && m.Type == daemon.TypeError {
		err = errors.New(m.Error)
	}
	if err != nil {
		fmt.Fprintln(env.stderr, err)
		return 1
	}
	fmt.Fprintln(env.stdout, "iptal edildi:", fl.Arg(0))
	return 0
}

func yesNo(b bool) string {
	if b {
		return "evet"
	}
	return "-"
}

func orDefault(s, d string) string {
	if strings.TrimSpace(s) == "" {
		return d
	}
	return s
}
