// Command agentd, Agatha ajanının giriş noktasıdır.
//
// Tek seferlik ReAct ajanı: verilen isteği çalışma dizini içinde dosya
// okuma/listeleme, (kullanıcı onayıyla) düzenleme ve kabuk komutu
// çalıştırma araçlarıyla yürütür.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/syhgorath/agatha/internal/agent"
	"github.com/syhgorath/agatha/internal/audit"
	"github.com/syhgorath/agatha/internal/daemon"
	"github.com/syhgorath/agatha/internal/engine"
	"github.com/syhgorath/agatha/internal/events"
	"github.com/syhgorath/agatha/internal/events/types"
	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/mcp"
	"github.com/syhgorath/agatha/internal/proc"
	"github.com/syhgorath/agatha/internal/security"
	"github.com/syhgorath/agatha/internal/store"
)

// Version, derleme sırasında -ldflags "-X main.Version=..." ile atanır.
var Version = "dev"

const (
	defaultOllamaURL = "http://localhost:11434/v1"
	defaultModel     = "qwen3:8b"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], runEnv{
		stdin: os.Stdin, stdout: os.Stdout, stderr: os.Stderr, interactive: isTerminal(os.Stdin),
	}))
}

// runEnv, run'ın dış dünyayla bağlantısıdır; testler bunu sahteleriyle doldurur.
type runEnv struct {
	stdin          io.Reader
	stdout, stderr io.Writer
	interactive    bool // stdin bir terminal mi (onay sorulabilir mi)
}

func run(ctx context.Context, args []string, env runEnv) int {
	if len(args) > 0 {
		switch args[0] {
		case "checkpoints":
			return runCheckpoints(ctx, args[1:], env)
		case "rollback":
			return runRollback(ctx, args[1:], env)
		case "serve":
			return runServe(ctx, args[1:], env)
		case "attach":
			return runAttach(ctx, args[1:], env)
		case "sessions":
			return runSessions(ctx, args[1:], env)
		case "cancel":
			return runCancel(ctx, args[1:], env)
		case "memory":
			return runMemory(ctx, args[1:], env)
		case "mcp":
			return runMCP(ctx, args[1:], env)
		}
	}
	stdout, stderr := env.stdout, env.stderr
	fl := flag.NewFlagSet("agentd", flag.ContinueOnError)
	fl.SetOutput(stderr)
	fl.Usage = func() {
		fmt.Fprintf(stderr, "Kullanım: agentd [bayraklar] \"<istek>\"\n"+
			"         agentd --daemon \"<istek>\"     (isteği arka plandaki daemon'a gönder)\n"+
			"         agentd serve | sessions | attach <oturum> | cancel <oturum>\n"+
			"         agentd --resume <oturum> [\"ek talimat\"]   (kesilmiş oturumu sürdür)\n"+
			"         agentd memory [--workspace dizin] list | forget <id> | clear --yes   (proje hafızası)\n"+
			"         agentd mcp [--workspace dizin] list   (bu workspace'te açılan MCP sunucuları ve araçları)\n"+
			"         agentd checkpoints [--workspace dizin]\n"+
			"         agentd rollback [--workspace dizin] [--yes] <ref>\n\nBayraklar:\n")
		fl.PrintDefaults()
	}

	baseURL := fl.String("ollama-url", envOr("AGENTD_OLLAMA_URL", defaultOllamaURL), "OpenAI uyumlu uç nokta (env AGENTD_OLLAMA_URL)")
	model := fl.String("model", envOr("AGENTD_OLLAMA_MODEL", defaultModel), "model adı (env AGENTD_OLLAMA_MODEL)")
	apiKeyEnv := fl.String("api-key-env", "OPENAI_API_KEY", "API anahtarının okunacağı ortam değişkeni (boşsa anahtar gönderilmez)")
	workspace := fl.String("workspace", ".", "ajanın erişebileceği çalışma dizini (workspace root)")
	maxSteps := fl.Int("max-steps", engine.DefaultMaxSteps, "en fazla model çağrısı")
	timeout := fl.Duration("timeout", 120*time.Second, "tek bir model çağrısının zaman aşımı")
	reasoning := fl.String("reasoning-effort", envOr("AGENTD_REASONING_EFFORT", ""), "düşünme modellerinde akıl yürütme: none|low|medium|high; boş: sunucu varsayılanı (env AGENTD_REASONING_EFFORT). Ollama'da none düşünmeyi kapatır")
	llmConcurrency := fl.Int("llm-concurrency", envInt("AGENTD_LLM_CONCURRENCY", 0), "model sunucusuna aynı anda giden en fazla istek; 0: yerel sunucuda 1, uzakta 10 (Ollama'da artırmak için OLLAMA_NUM_PARALLEL de gerekir; env AGENTD_LLM_CONCURRENCY)")
	noSubAgents := fl.Bool("no-subagents", false, "alt ajan başlatan spawn_subagent aracını kapat")
	tokenBudget := fl.Int("token-budget", envInt("AGENTD_TOKEN_BUDGET", agent.DefaultTokenBudget), "oturum başına en fazla token (prompt+completion, sağlayıcı ile tahminin büyüğü sayılır); 0: sınırsız (env AGENTD_TOKEN_BUDGET)")
	contextTokens := fl.Int("context-tokens", envInt("AGENTD_CONTEXT_TOKENS", defaultContextTokens), "modelin bağlam penceresi (token); %75'inde eski adımlar özetlenir, 0: kapalı (env AGENTD_CONTEXT_TOKENS)")
	logDir := fl.String("log-dir", dataPath("logs"), "kırpılan araç çıktılarının tam halinin yazıldığı dizin (boş: yazılmaz)")
	readOnly := fl.Bool("read-only", false, "yalnızca okuma araçları (edit_file ve bash_exec kapalı)")
	auditPath := fl.String("audit-log", dataPath("audit.jsonl"), "JSONL audit log dosyası (boş: kapalı)")
	dbPath := fl.String("db", envOr("AGENTD_DB_PATH", dataPath("agatha.db")), "SQLite veritabanı (boş: kapalı; env AGENTD_DB_PATH)")
	logLevel := fl.String("log-level", envOr("AGENTD_LOG_LEVEL", "info"), "log seviyesi: debug|info|warn|error (env AGENTD_LOG_LEVEL)")
	showVersion := fl.Bool("version", false, "sürümü yazdır ve çık")
	useDaemon := fl.Bool("daemon", false, "isteği çalışan daemon'a gönder (agentd serve)")
	socket := fl.String("socket", defaultSocket(), "daemon soketi (env AGENTD_SOCKET_PATH)")
	mcpConfig := fl.String("mcp-config", envOr("AGENTD_MCP_CONFIG", dataPath("mcp.json")), "MCP sunucu yapılandırması (yoksa MCP kapalı; env AGENTD_MCP_CONFIG)")
	resumeID := fl.String("resume", "", "kesilmiş (paused/failed) oturumu kayıtlı geçmişinden sürdür; istek metni verilirse ek talimattır")

	if err := fl.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *showVersion {
		fmt.Fprintln(stdout, "agentd", Version)
		return 0
	}

	prompt := strings.TrimSpace(strings.Join(fl.Args(), " "))
	if prompt == "" && *resumeID == "" {
		fl.Usage()
		return 2
	}

	if *useDaemon && *resumeID != "" {
		return runSubmit(ctx, *socket, daemon.Message{Type: daemon.TypeResume, SessionID: *resumeID, Prompt: prompt}, env)
	}
	if *useDaemon {
		root, err := filepath.Abs(*workspace)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		m := ""
		if flagSet(fl, "model") {
			m = *model
		}
		return runSubmit(ctx, *socket, daemon.Message{Prompt: prompt, Workspace: root, Model: m,
			ReadOnly: *readOnly, MaxSteps: *maxSteps}, env)
	}

	if err := llm.ValidateReasoningEffort(*reasoning); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	var level slog.Level
	if err := level.UnmarshalText([]byte(*logLevel)); err != nil {
		fmt.Fprintf(stderr, "geçersiz log seviyesi %q\n", *logLevel)
		return 2
	}
	logOut := &heldWriter{w: stderr}
	logger := slog.New(slog.NewTextHandler(logOut, &slog.HandlerOptions{Level: level}))

	apiKey := ""
	if *apiKeyEnv != "" {
		apiKey = os.Getenv(*apiKeyEnv)
	}

	auditLog := (*audit.Logger)(nil)
	if *auditPath != "" {
		var err error
		if auditLog, err = audit.Open(*auditPath); err != nil {
			logger.Error("audit log açılamadı", "err", err)
			return 1
		}
		defer auditLog.Close()
	}

	sessionID := newSessionID()
	var st *store.Store
	if *dbPath != "" {
		var err error
		if st, err = store.Open(ctx, *dbPath); err != nil {
			logger.Error("veritabanı açılamadı", "path", *dbPath, "err", err)
			return 1
		}
		defer st.Close()
		recoverSessions(ctx, st, logger)
	}

	var resume *store.ResumeInfo
	if *resumeID != "" {
		if st == nil {
			logger.Error("--resume kalıcı geçmiş gerektirir; --db boş olamaz")
			return 2
		}
		ri, err := st.LoadForResume(ctx, *resumeID, otherOwnerAlive)
		if err != nil {
			logger.Error("oturum sürdürülemiyor", "session", *resumeID, "err", err)
			return 1
		}
		if flagSet(fl, "workspace") {
			if abs, _ := filepath.Abs(*workspace); abs != ri.Workspace {
				logger.Error("oturum başka bir workspace'e ait", "session", ri.ID, "workspace", ri.Workspace)
				return 2
			}
		}
		resume = &ri
		sessionID, *workspace = ri.ID, ri.Workspace
		*readOnly = *readOnly || ri.ReadOnly
		if !flagSet(fl, "model") {
			*model = ri.Model
		}
	}

	mcpCfg, err := mcp.Load(*mcpConfig)
	if err != nil {
		logger.Error("MCP yapılandırması okunamadı", "err", err)
		return 1
	}

	var approver security.Approver = security.DenyAll{}
	if env.interactive {
		cli := newCLIApprover(env.stdin, stderr)
		cli.hold = logOut.hold
		approver = cli
	} else if !*readOnly {
		logger.Warn("stdin bir terminal değil; onay gerektiren her işlem reddedilecek")
	}

	bus := events.NewBus()
	subscribeLogs(bus, logger)

	sess, err := agent.Build(ctx, agent.Options{
		SessionID: sessionID, Workspace: *workspace,
		BaseURL: *baseURL, APIKey: apiKey, Model: *model, Timeout: *timeout, MaxSteps: *maxSteps, ReadOnly: *readOnly,
		ContextTokens: *contextTokens, LogDir: *logDir, ReasoningEffort: *reasoning, TokenBudget: *tokenBudget, Retry: &retryPolicy,
		MCP: mcpCfg, Version: Version, NoSubAgents: *noSubAgents, LLMLimit: llmLimit(*llmConcurrency, *baseURL),
		Store: st, Audit: auditLog, Approver: approver, Bus: bus, Logger: logger,
	})
	if err != nil {
		logger.Error(err.Error())
		return 1
	}
	defer sess.Close()
	eng, root := sess.Engine, sess.Workspace

	logger.Info("agentd başlıyor", "version", Version, "session", sessionID, "model", *model, "url", *baseURL, "workspace", root,
		"resume", resume != nil)
	var res *engine.Result
	if resume != nil {
		res, err = eng.Resume(ctx, resume.Messages, prompt)
	} else {
		res, err = eng.Run(ctx, prompt)
	}
	switch {
	case errors.Is(err, security.ErrApprovalTimeout):
		logger.Warn("oturum onay beklerken duraklatıldı", "session", sessionID,
			"sürdürmek için", "agentd --resume "+sessionID)
		return exitPaused
	case errors.Is(err, engine.ErrTokenBudget):
		logger.Error("token bütçesi aşıldı", "err", err, "steps", res.Steps,
			"sürdürmek için", "agentd --resume "+sessionID+" (gerekirse --token-budget ile)")
		return 1
	case err != nil:
		logger.Error("oturum başarısız", "err", err, "steps", res.Steps)
		return 1
	}

	fmt.Fprintln(stdout, res.Answer)
	printWarning(stderr, res.Warning)
	logger.Info("oturum tamamlandı", "steps", res.Steps,
		"prompt_tokens", res.Usage.PromptTokens, "completion_tokens", res.Usage.CompletionTokens)
	return 0
}

// printWarning, doğrulanmamış bir sonucu kullanıcıya cevabın ardından bildirir.
func printWarning(w io.Writer, warning string) {
	if warning != "" {
		fmt.Fprintf(w, "\n⚠ DOĞRULANMADI: %s.\n", warning)
	}
}

// flagSet, bayrağın komut satırında açıkça verilip verilmediğini söyler.
func flagSet(fl *flag.FlagSet, name string) bool {
	found := false
	fl.Visit(func(f *flag.Flag) {
		if f.Name == name {
			found = true
		}
	})
	return found
}

// defaultContextTokens, model bağlam penceresinin varsayılanıdır. Ollama'nın
// OpenAI uyumlu uç noktası pencereyi istek başına ayarlamaz; sunucu tarafında
// OLLAMA_CONTEXT_LENGTH ile aynı değere ayarlanmalıdır.
const defaultContextTokens = 8192

func envInt(key string, fallback int) int {
	if v, err := strconv.Atoi(os.Getenv(key)); err == nil {
		return v
	}
	return fallback
}

// llmLimit, --llm-concurrency değerini istek sınırına çevirir.
func llmLimit(n int, baseURL string) llm.Semaphore {
	if n <= 0 {
		n = llm.DefaultConcurrency(baseURL)
	}
	return llm.NewSemaphore(n)
}

// retryPolicy, sağlayıcı yeniden deneme ayarıdır (testler kısaltır).
var retryPolicy = llm.DefaultRetry

// exitPaused, oturum onay beklerken duraklatıldığında dönen çıkış kodudur.
const exitPaused = 3

// otherOwnerAlive, oturumun sahibi olan sürecin hâlâ çalışıp çalışmadığını
// söyler; sahibi bu süreçse çalışmıyor sayılır. Bu süreçte oturum ya bitmiştir
// (tek seferlik kip) ya da daemon onu canlı oturumlarında tutuyordur (daemon
// sürdürmeden önce bunu ayrıca denetler).
func otherOwnerAlive(pid int, started string) bool {
	return pid != os.Getpid() && proc.Alive(pid, started)
}

// recoverSessions, sahibi artık çalışmayan yarım oturumları kapatır.
func recoverSessions(ctx context.Context, st *store.Store, logger *slog.Logger) {
	rep, err := st.Recover(ctx, proc.Alive)
	if err != nil {
		logger.Warn("çökme kurtarma başarısız", "err", err)
		return
	}
	if len(rep.Failed)+len(rep.Abandoned) > 0 {
		logger.Info("yarım kalan oturumlar kapatıldı", "failed", len(rep.Failed), "abandoned", len(rep.Abandoned))
	}
	for _, id := range rep.Resumable {
		logger.Info("kesilmiş oturum sürdürülebilir", "session", id, "komut", "agentd --resume "+id)
	}
	if len(rep.Skipped) > 0 {
		logger.Debug("başka bir süreçte çalışan oturumlara dokunulmadı", "count", len(rep.Skipped))
	}
}

func subscribeLogs(bus *events.Bus, logger *slog.Logger) {
	bus.Subscribe(types.KindStateChanged, func(_ context.Context, ev types.Envelope) error {
		p := ev.Payload.(types.StateChanged)
		logger.Debug("durum", "from", p.From, "to", p.To, "step", p.Step)
		return nil
	})
	bus.Subscribe(types.KindToolCallRequested, func(_ context.Context, ev types.Envelope) error {
		p := ev.Payload.(types.ToolCallRequested)
		attrs := []any{"tool", p.Tool, "args", p.Arguments, "step", p.Step}
		if ev.TraceID != ev.SessionID {
			attrs = append(attrs, "alt_ajan", ev.SessionID)
		}
		logger.Info("araç", attrs...)
		return nil
	})
}

// dataPath, ~/.agentd altındaki bir dosyanın yolunu döner.
func dataPath(name string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".agentd", name)
}

func newSessionID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
