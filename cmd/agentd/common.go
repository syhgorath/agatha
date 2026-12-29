package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/syhgorath/agatha/internal/agent"
	"github.com/syhgorath/agatha/internal/audit"
	"github.com/syhgorath/agatha/internal/engine"
	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/mcp"
	"github.com/syhgorath/agatha/internal/store"
)

// commonFlags, model çalıştıran tüm komutların (agentd, serve, plan) ortak bayraklarıdır.
type commonFlags struct {
	baseURL, model, apiKeyEnv, reasoning           *string
	logDir, auditPath, dbPath, logLevel, mcpConfig *string
	timeout                                        *time.Duration
	llmConcurrency, tokenBudget, contextTokens     *int
	subAgentTokens                                 *int
	noSubAgents                                    *bool
}

func addCommonFlags(fl *flag.FlagSet) *commonFlags {
	return &commonFlags{
		baseURL:        fl.String("ollama-url", envOr("AGENTD_OLLAMA_URL", defaultOllamaURL), "OpenAI uyumlu uç nokta (env AGENTD_OLLAMA_URL)"),
		model:          fl.String("model", envOr("AGENTD_OLLAMA_MODEL", defaultModel), "model adı (env AGENTD_OLLAMA_MODEL)"),
		apiKeyEnv:      fl.String("api-key-env", "OPENAI_API_KEY", "API anahtarının okunacağı ortam değişkeni (boşsa anahtar gönderilmez)"),
		timeout:        fl.Duration("timeout", 120*time.Second, "tek bir model çağrısının zaman aşımı"),
		reasoning:      fl.String("reasoning-effort", envOr("AGENTD_REASONING_EFFORT", ""), "düşünme modellerinde akıl yürütme: none|low|medium|high; boş: sunucu varsayılanı (env AGENTD_REASONING_EFFORT). Ollama'da none düşünmeyi kapatır"),
		llmConcurrency: fl.Int("llm-concurrency", envInt("AGENTD_LLM_CONCURRENCY", 0), "model sunucusuna aynı anda giden en fazla istek; 0: yerel sunucuda 1, uzakta 10 (Ollama'da artırmak için OLLAMA_NUM_PARALLEL de gerekir; env AGENTD_LLM_CONCURRENCY)"),
		noSubAgents:    fl.Bool("no-subagents", false, "alt ajan başlatan spawn_subagent aracını kapat"),
		tokenBudget:    fl.Int("token-budget", envInt("AGENTD_TOKEN_BUDGET", agent.DefaultTokenBudget), "oturum başına en fazla token (prompt+completion, sağlayıcı ile tahminin büyüğü sayılır); 0: sınırsız (env AGENTD_TOKEN_BUDGET)"),
		subAgentTokens: fl.Int("subagent-tokens", envInt("AGENTD_SUBAGENT_TOKENS", engine.DefaultSubAgentTokens), "bir alt ajanın ya da plan görevinin en fazla token'ı; --token-budget'ı aşamaz (env AGENTD_SUBAGENT_TOKENS)"),
		contextTokens:  fl.Int("context-tokens", envInt("AGENTD_CONTEXT_TOKENS", defaultContextTokens), "modelin bağlam penceresi (token); %75'inde eski adımlar özetlenir, 0: kapalı (env AGENTD_CONTEXT_TOKENS)"),
		logDir:         fl.String("log-dir", dataPath("logs"), "kırpılan araç çıktılarının tam halinin yazıldığı dizin (boş: yazılmaz)"),
		auditPath:      fl.String("audit-log", dataPath("audit.jsonl"), "JSONL audit log dosyası (boş: kapalı)"),
		dbPath:         fl.String("db", envOr("AGENTD_DB_PATH", dataPath("agatha.db")), "SQLite veritabanı (boş: kapalı; env AGENTD_DB_PATH)"),
		logLevel:       fl.String("log-level", envOr("AGENTD_LOG_LEVEL", "info"), "log seviyesi: debug|info|warn|error (env AGENTD_LOG_LEVEL)"),
		mcpConfig:      fl.String("mcp-config", envOr("AGENTD_MCP_CONFIG", dataPath("mcp.json")), "MCP sunucu yapılandırması (yoksa MCP kapalı; env AGENTD_MCP_CONFIG). Her oturum kendi sunucu süreçlerini açar"),
	}
}

// services, ortak bayraklarla açılan kaynaklardır.
type services struct {
	logger *slog.Logger
	audit  *audit.Logger
	store  *store.Store // nil: --db boş
	mcp    *mcp.Config
	apiKey string
	limit  llm.Semaphore
}

func (s *services) Close() {
	s.audit.Close()
	if s.store != nil {
		s.store.Close()
	}
}

// open, bayrakları doğrular ve kaynakları açar. Başarısızsa nedenini yazar,
// nil ve çıkış kodunu döner.
func (c *commonFlags) open(ctx context.Context, out io.Writer) (_ *services, code int) {
	if err := llm.ValidateReasoningEffort(*c.reasoning); err != nil {
		fmt.Fprintln(out, err)
		return nil, 2
	}
	if *c.subAgentTokens < engine.MinSubAgentTokens {
		fmt.Fprintf(out, "--subagent-tokens en az %d olmalı\n", engine.MinSubAgentTokens)
		return nil, 2
	}
	var level slog.Level
	if err := level.UnmarshalText([]byte(*c.logLevel)); err != nil {
		fmt.Fprintf(out, "geçersiz log seviyesi %q\n", *c.logLevel)
		return nil, 2
	}
	s := &services{logger: slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{Level: level})), limit: llmLimit(*c.llmConcurrency, *c.baseURL)}
	if *c.apiKeyEnv != "" {
		s.apiKey = os.Getenv(*c.apiKeyEnv)
	}
	var err error
	if s.mcp, err = mcp.Load(*c.mcpConfig); err != nil {
		s.logger.Error("MCP yapılandırması okunamadı", "err", err)
		return nil, 1
	}
	if *c.auditPath != "" {
		if s.audit, err = audit.Open(*c.auditPath); err != nil {
			s.logger.Error("audit log açılamadı", "err", err)
			return nil, 1
		}
	}
	if *c.dbPath != "" {
		if s.store, err = store.Open(ctx, *c.dbPath); err != nil {
			s.logger.Error("veritabanı açılamadı", "path", *c.dbPath, "err", err)
			s.audit.Close()
			return nil, 1
		}
		recoverSessions(ctx, s.store, s.logger)
	}
	return s, 0
}

// options, oturum ayarlarının ortak kısmını doldurur.
func (c *commonFlags) options(s *services) agent.Options {
	return agent.Options{
		BaseURL: *c.baseURL, APIKey: s.apiKey, Model: *c.model, Timeout: *c.timeout,
		ContextTokens: *c.contextTokens, LogDir: *c.logDir, ReasoningEffort: *c.reasoning, TokenBudget: *c.tokenBudget, SubAgentTokens: *c.subAgentTokens, Retry: &retryPolicy,
		MCP: s.mcp, Version: Version, NoSubAgents: *c.noSubAgents, LLMLimit: s.limit,
		Store: s.store, Audit: s.audit, Logger: s.logger,
	}
}

// parseCommand, "agentd plan edit t1 …" gibi alt komutları ayırır; bayraklar
// alt komuttan sonra da gelebilir. want, komut başına en az ve en çok
// argüman sayısıdır. Komut çalıştırılmayacaksa boş ad ve çıkış kodu döner.
func parseCommand(fl *flag.FlagSet, args []string, want map[string][2]int) (cmd string, rest []string, code int) {
	if err := fl.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return "", nil, 0
		}
		return "", nil, 2
	}
	if cmd = fl.Arg(0); fl.NArg() > 0 {
		for left := fl.Args()[1:]; len(left) > 0; {
			if err := fl.Parse(left); err != nil {
				return "", nil, 2
			}
			if fl.NArg() == 0 {
				break
			}
			rest, left = append(rest, fl.Arg(0)), fl.Args()[1:]
		}
	}
	if n, ok := want[cmd]; !ok || len(rest) < n[0] || len(rest) > n[1] {
		fl.Usage()
		return "", nil, 2
	}
	return cmd, rest, 0
}

// loadResume, --resume verildiyse oturumu yükler; workspace, model ve salt
// okunur kip kayıtlı oturumdan gelir. id boşsa nil döner. Oturum
// sürdürülemiyorsa nedenini loglar ve sıfırdan farklı çıkış kodu döner.
func (c *commonFlags) loadResume(ctx context.Context, svc *services, fl *flag.FlagSet, id string, workspace *string, readOnly *bool) (*store.ResumeInfo, int) {
	if id == "" {
		return nil, 0
	}
	if svc.store == nil {
		svc.logger.Error("--resume kalıcı geçmiş gerektirir; --db boş olamaz")
		return nil, 2
	}
	ri, err := svc.store.LoadForResume(ctx, id, otherOwnerAlive)
	if err != nil {
		svc.logger.Error("oturum sürdürülemiyor", "session", id, "err", err)
		return nil, 1
	}
	if flagSet(fl, "workspace") {
		if abs, _ := filepath.Abs(*workspace); abs != ri.Workspace {
			svc.logger.Error("oturum başka bir workspace'e ait", "session", ri.ID, "workspace", ri.Workspace)
			return nil, 2
		}
	}
	*workspace = ri.Workspace
	*readOnly = *readOnly || ri.ReadOnly
	if !flagSet(fl, "model") {
		*c.model = ri.Model
	}
	return &ri, 0
}
