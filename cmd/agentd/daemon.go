package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/syhgorath/agatha/internal/agent"
	"github.com/syhgorath/agatha/internal/audit"
	"github.com/syhgorath/agatha/internal/daemon"
	"github.com/syhgorath/agatha/internal/engine"
	"github.com/syhgorath/agatha/internal/events"
	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/mcp"
	"github.com/syhgorath/agatha/internal/security"
	"github.com/syhgorath/agatha/internal/store"
)

func defaultSocket() string { return envOr("AGENTD_SOCKET_PATH", dataPath("agentd.sock")) }

// runServe, daemon'ı ön planda çalıştırır (systemd/launchd ile ya da bir
// terminalde). SIGINT/SIGTERM ile kapanır.
func runServe(ctx context.Context, args []string, env runEnv) int {
	fl := flag.NewFlagSet("agentd serve", flag.ContinueOnError)
	fl.SetOutput(env.stderr)
	socket := fl.String("socket", defaultSocket(), "Unix domain socket yolu (env AGENTD_SOCKET_PATH)")
	baseURL := fl.String("ollama-url", envOr("AGENTD_OLLAMA_URL", defaultOllamaURL), "OpenAI uyumlu uç nokta (env AGENTD_OLLAMA_URL)")
	model := fl.String("model", envOr("AGENTD_OLLAMA_MODEL", defaultModel), "varsayılan model (env AGENTD_OLLAMA_MODEL)")
	apiKeyEnv := fl.String("api-key-env", "OPENAI_API_KEY", "API anahtarının okunacağı ortam değişkeni")
	timeout := fl.Duration("timeout", 120*time.Second, "tek bir model çağrısının zaman aşımı")
	auditPath := fl.String("audit-log", dataPath("audit.jsonl"), "JSONL audit log dosyası (boş: kapalı)")
	dbPath := fl.String("db", envOr("AGENTD_DB_PATH", dataPath("agatha.db")), "SQLite veritabanı (boş: kapalı)")
	reasoning := fl.String("reasoning-effort", envOr("AGENTD_REASONING_EFFORT", ""), "düşünme modellerinde akıl yürütme: none|low|medium|high; boş: sunucu varsayılanı (env AGENTD_REASONING_EFFORT). Ollama'da none düşünmeyi kapatır")
	llmConcurrency := fl.Int("llm-concurrency", envInt("AGENTD_LLM_CONCURRENCY", 0), "model sunucusuna aynı anda giden en fazla istek; 0: yerel sunucuda 1, uzakta 10 (Ollama'da artırmak için OLLAMA_NUM_PARALLEL de gerekir; env AGENTD_LLM_CONCURRENCY)")
	noSubAgents := fl.Bool("no-subagents", false, "alt ajan başlatan spawn_subagent aracını kapat")
	tokenBudget := fl.Int("token-budget", envInt("AGENTD_TOKEN_BUDGET", agent.DefaultTokenBudget), "oturum başına en fazla token (prompt+completion, sağlayıcı ile tahminin büyüğü sayılır); 0: sınırsız (env AGENTD_TOKEN_BUDGET)")
	contextTokens := fl.Int("context-tokens", envInt("AGENTD_CONTEXT_TOKENS", defaultContextTokens), "modelin bağlam penceresi (token); %75'inde eski adımlar özetlenir, 0: kapalı (env AGENTD_CONTEXT_TOKENS)")
	logDir := fl.String("log-dir", dataPath("logs"), "kırpılan araç çıktılarının tam halinin yazıldığı dizin (boş: yazılmaz)")
	logLevel := fl.String("log-level", envOr("AGENTD_LOG_LEVEL", "info"), "log seviyesi")
	mcpConfig := fl.String("mcp-config", envOr("AGENTD_MCP_CONFIG", dataPath("mcp.json")), "MCP sunucu yapılandırması (yoksa MCP kapalı; env AGENTD_MCP_CONFIG). Her oturum kendi sunucu süreçlerini açar")
	if err := fl.Parse(args); err != nil {
		return 2
	}
	if err := llm.ValidateReasoningEffort(*reasoning); err != nil {
		fmt.Fprintln(env.stderr, err)
		return 2
	}
	var level slog.Level
	if err := level.UnmarshalText([]byte(*logLevel)); err != nil {
		fmt.Fprintf(env.stderr, "geçersiz log seviyesi %q\n", *logLevel)
		return 2
	}
	logger := slog.New(slog.NewTextHandler(env.stderr, &slog.HandlerOptions{Level: level}))

	apiKey := ""
	if *apiKeyEnv != "" {
		apiKey = os.Getenv(*apiKeyEnv)
	}
	mcpCfg, err := mcp.Load(*mcpConfig)
	if err != nil {
		logger.Error("MCP yapılandırması okunamadı", "err", err)
		return 1
	}
	var auditLog *audit.Logger
	if *auditPath != "" {
		var err error
		if auditLog, err = audit.Open(*auditPath); err != nil {
			logger.Error("audit log açılamadı", "err", err)
			return 1
		}
		defer auditLog.Close()
	}
	var st *store.Store
	if *dbPath != "" {
		var err error
		if st, err = store.Open(ctx, *dbPath); err != nil {
			logger.Error("veritabanı açılamadı", "err", err)
			return 1
		}
		defer st.Close()
		recoverSessions(ctx, st, logger)
	}

	// Tüm oturumlar aynı sağlayıcıyı kullandığı için devre kesici paylaşılır:
	// sunucu çökükse yeni oturumlar beklemeden hata alır.
	breaker := agent.NewBreaker()
	limit := llmLimit(*llmConcurrency, *baseURL)
	build := func(ctx context.Context, req daemon.Message, id string, ap security.Approver, bus *events.Bus) (daemon.Runner, string, func(), error) {
		m := *model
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
			if req.Model == "" {
				m = ri.Model
			}
		}
		sess, err := agent.Build(ctx, agent.Options{
			SessionID: id, Workspace: req.Workspace, BaseURL: *baseURL, APIKey: apiKey, Model: m,
			Timeout: *timeout, MaxSteps: req.MaxSteps, ReadOnly: req.ReadOnly,
			ContextTokens: *contextTokens, LogDir: *logDir, ReasoningEffort: *reasoning, TokenBudget: *tokenBudget, Retry: &retryPolicy, Breaker: breaker,
			MCP: mcpCfg, Version: Version, NoSubAgents: *noSubAgents, LLMLimit: limit,
			Store: st, Audit: auditLog, Approver: ap, Bus: bus, Logger: logger.With("session", id),
		})
		if err != nil {
			return nil, "", nil, err
		}
		if resume != nil {
			return resumeRunner{sess.Engine, resume.Messages}, sess.Workspace, sess.Close, nil
		}
		return sess.Engine, sess.Workspace, sess.Close, nil
	}

	srv, err := daemon.Listen(daemon.Config{SocketPath: *socket, Build: build, Store: st, Logger: logger})
	if err != nil {
		logger.Error("daemon başlatılamadı", "socket", *socket, "err", err)
		return 1
	}
	pidFile := dataPath("agentd.pid")
	_ = os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600)
	defer os.Remove(pidFile)

	logger.Info("agentd daemon dinliyor", "version", Version, "socket", *socket, "model", *model)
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
	eng     *engine.Engine
	history []llm.Message
}

func (r resumeRunner) Run(ctx context.Context, prompt string) (*engine.Result, error) {
	return r.eng.Resume(ctx, r.history, prompt)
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
				if err := c.Send(daemon.Message{Type: daemon.TypeApprove, SessionID: id, Responses: resp}); err != nil {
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
