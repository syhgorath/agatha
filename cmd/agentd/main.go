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
	"strings"
	"syscall"
	"time"

	"github.com/syhgorath/agatha/internal/audit"
	"github.com/syhgorath/agatha/internal/engine"
	"github.com/syhgorath/agatha/internal/events"
	"github.com/syhgorath/agatha/internal/events/types"
	gitpkg "github.com/syhgorath/agatha/internal/git"
	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/redact"
	"github.com/syhgorath/agatha/internal/security"
	"github.com/syhgorath/agatha/internal/store"
	"github.com/syhgorath/agatha/internal/tools"
	"github.com/syhgorath/agatha/internal/tools/shell"
)

// Version, derleme sırasında -ldflags "-X main.Version=..." ile atanır.
var Version = "dev"

const (
	defaultOllamaURL = "http://localhost:11434/v1"
	defaultModel     = "qwen2.5-coder:7b"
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
		}
	}
	stdout, stderr := env.stdout, env.stderr
	fl := flag.NewFlagSet("agentd", flag.ContinueOnError)
	fl.SetOutput(stderr)
	fl.Usage = func() {
		fmt.Fprintf(stderr, "Kullanım: agentd [bayraklar] \"<istek>\"\n"+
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
	readOnly := fl.Bool("read-only", false, "yalnızca okuma araçları (edit_file ve bash_exec kapalı)")
	auditPath := fl.String("audit-log", dataPath("audit.jsonl"), "JSONL audit log dosyası (boş: kapalı)")
	dbPath := fl.String("db", envOr("AGENTD_DB_PATH", dataPath("agatha.db")), "SQLite veritabanı (boş: kapalı; env AGENTD_DB_PATH)")
	logLevel := fl.String("log-level", envOr("AGENTD_LOG_LEVEL", "info"), "log seviyesi: debug|info|warn|error (env AGENTD_LOG_LEVEL)")
	showVersion := fl.Bool("version", false, "sürümü yazdır ve çık")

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
	if prompt == "" {
		fl.Usage()
		return 2
	}

	var level slog.Level
	if err := level.UnmarshalText([]byte(*logLevel)); err != nil {
		fmt.Fprintf(stderr, "geçersiz log seviyesi %q\n", *logLevel)
		return 2
	}
	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: level}))

	root, err := filepath.Abs(*workspace)
	if err != nil {
		logger.Error("workspace çözümlenemedi", "err", err)
		return 1
	}
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		logger.Error("workspace bir dizin değil", "path", root)
		return 1
	}

	apiKey := ""
	if *apiKeyEnv != "" {
		apiKey = os.Getenv(*apiKeyEnv)
	}

	auditLog := (*audit.Logger)(nil)
	if *auditPath != "" {
		if auditLog, err = audit.Open(*auditPath); err != nil {
			logger.Error("audit log açılamadı", "err", err)
			return 1
		}
		defer auditLog.Close()
	}

	sessionID := newSessionID()
	cfg := engine.Config{SessionID: sessionID, Workspace: root, Provider: "openai-compatible"}

	if *dbPath != "" {
		st, err := store.Open(ctx, *dbPath)
		if err != nil {
			logger.Error("veritabanı açılamadı", "path", *dbPath, "err", err)
			return 1
		}
		defer st.Close()
		cfg.Store = st
	}

	registry := tools.NewReadOnlyRegistry(root)
	if !*readOnly {
		switch cp, err := gitpkg.New(ctx, root, sessionID); {
		case errors.Is(err, gitpkg.ErrNotRepo):
			logger.Warn("workspace bir git deposunda değil; checkpoint ve geri alma kapalı")
		case err != nil:
			logger.Warn("checkpoint kullanılamıyor", "err", err)
		default:
			cfg.Checkpointer = cp
			if n, err := cp.Prune(ctx, checkpointRetention); err == nil && n > 0 {
				logger.Debug("eski checkpoint'ler temizlendi", "count", n)
			}
		}
		registry = tools.NewWorkspaceRegistry(root)
		bash := shell.New(root)
		defer bash.Close()
		registry.Register(bash)
	}

	var approver security.Approver = security.DenyAll{}
	if env.interactive {
		approver = newCLIApprover(env.stdin, stderr)
	} else if !*readOnly {
		logger.Warn("stdin bir terminal değil; onay gerektiren her işlem reddedilecek")
	}

	bus := events.NewBus()
	subscribeLogs(bus, logger)

	client := llm.NewClient(*baseURL, apiKey, *model, *timeout)
	cfg.MaxSteps = *maxSteps
	cfg.Model = *model
	cfg.Approver = approver
	cfg.Redactor = redact.New(apiKey, os.Getenv("OPENAI_API_KEY"), os.Getenv("ANTHROPIC_API_KEY"))
	cfg.Audit = auditLog
	eng := engine.New(client, registry, bus, cfg)

	logger.Info("agentd başlıyor", "version", Version, "session", sessionID, "model", *model, "url", *baseURL, "workspace", root)
	res, err := eng.Run(ctx, prompt)
	if err != nil {
		logger.Error("oturum başarısız", "err", err, "steps", res.Steps)
		return 1
	}

	fmt.Fprintln(stdout, res.Answer)
	logger.Info("oturum tamamlandı", "steps", res.Steps,
		"prompt_tokens", res.Usage.PromptTokens, "completion_tokens", res.Usage.CompletionTokens)
	return 0
}

func subscribeLogs(bus *events.Bus, logger *slog.Logger) {
	bus.Subscribe(types.KindStateChanged, func(_ context.Context, ev types.Envelope) error {
		p := ev.Payload.(types.StateChanged)
		logger.Debug("durum", "from", p.From, "to", p.To, "step", p.Step)
		return nil
	})
	bus.Subscribe(types.KindToolCallRequested, func(_ context.Context, ev types.Envelope) error {
		p := ev.Payload.(types.ToolCallRequested)
		logger.Info("araç", "tool", p.Tool, "args", p.Arguments, "step", p.Step)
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
