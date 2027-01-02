package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/syhgorath/agatha/internal/agent"
	"github.com/syhgorath/agatha/internal/audit"
	"github.com/syhgorath/agatha/internal/engine"
	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/llm/claude"
	"github.com/syhgorath/agatha/internal/mcp"
	"github.com/syhgorath/agatha/internal/node"
	"github.com/syhgorath/agatha/internal/router"
	"github.com/syhgorath/agatha/internal/store"
)

// Güçlü modelin konuştuğu API (--strong-provider).
const (
	providerOpenAI    = "openai"
	providerAnthropic = "anthropic"
)

// claudeEfforts, --strong-effort değerleridir; eski modeller bir kısmını
// desteklemez ve API hatayla bildirir.
var claudeEfforts = []string{"low", "medium", "high", "xhigh", "max"}

// commonFlags, model çalıştıran tüm komutların (agentd, serve, plan) ortak bayraklarıdır.
type commonFlags struct {
	baseURL, model, apiKeyEnv, reasoning           *string
	logDir, auditPath, dbPath, logLevel, mcpConfig *string
	nodesConfig, pluginsDir                        *string
	timeout                                        *time.Duration
	llmConcurrency, tokenBudget, contextTokens     *int
	subAgentTokens                                 *int
	noSubAgents                                    *bool
	strongModel, strongURL, strongKeyEnv           *string
	strongProvider, strongEffort                   *string
	tier, tag                                      *string
}

func addCommonFlags(fl *flag.FlagSet) *commonFlags {
	return &commonFlags{
		baseURL:        fl.String("ollama-url", envOr("AGENTD_OLLAMA_URL", defaultOllamaURL), "OpenAI uyumlu uç nokta (env AGENTD_OLLAMA_URL)"),
		model:          fl.String("model", envOr("AGENTD_OLLAMA_MODEL", defaultModel), "model adı (env AGENTD_OLLAMA_MODEL)"),
		apiKeyEnv:      fl.String("api-key-env", "OPENAI_API_KEY", "API anahtarının okunacağı ortam değişkeni (boşsa anahtar gönderilmez)"),
		timeout:        fl.Duration("timeout", 120*time.Second, "tek bir model çağrısının zaman aşımı"),
		reasoning:      fl.String("reasoning-effort", envOr("AGENTD_REASONING_EFFORT", ""), "düşünme modellerinde akıl yürütme: none|low|medium|high; boş: sunucu varsayılanı (env AGENTD_REASONING_EFFORT). Ollama'da none düşünmeyi kapatır"),
		llmConcurrency: fl.Int("llm-concurrency", envInt("AGENTD_LLM_CONCURRENCY", 0), "model sunucusuna aynı anda giden en fazla istek; 0: yerel sunucuda 1, uzakta 10 (Ollama'da artırmak için OLLAMA_NUM_PARALLEL de gerekir; env AGENTD_LLM_CONCURRENCY)"),
		strongModel:    fl.String("strong-model", envOr("AGENTD_STRONG_MODEL", ""), "zor adımların gideceği ikinci, güçlü model; boş: yönlendirme kapalı (env AGENTD_STRONG_MODEL)"),
		strongURL:      fl.String("strong-url", envOr("AGENTD_STRONG_URL", ""), "güçlü modelin adresi; boş: --ollama-url (anthropic ile Anthropic API). Uzak bir adres verilirse proje içeriği o sunucuya gider (env AGENTD_STRONG_URL)"),
		strongKeyEnv:   fl.String("strong-api-key-env", envOr("AGENTD_STRONG_API_KEY_ENV", ""), "--strong-url için API anahtarının okunacağı ortam değişkeni; boş: anahtar gönderilmez (env AGENTD_STRONG_API_KEY_ENV)"),
		strongProvider: fl.String("strong-provider", envOr("AGENTD_STRONG_PROVIDER", providerOpenAI), "güçlü modelin API'si: openai (OpenAI uyumlu, Ollama dahil) | anthropic (Claude; anahtar ANTHROPIC_API_KEY'den ya da \"ant auth login\" oturumundan; env AGENTD_STRONG_PROVIDER)"),
		strongEffort:   fl.String("strong-effort", envOr("AGENTD_STRONG_EFFORT", ""), "Claude'un düşünme düzeyi: low|medium|high|xhigh|max; boş: modelin varsayılanı. Yalnızca --strong-provider anthropic ile (env AGENTD_STRONG_EFFORT)"),
		tier:           fl.String("model-tier", envOr("AGENTD_MODEL_TIER", string(router.Auto)), "auto: adıma göre seç | local: hep --model | strong: hep --strong-model (env AGENTD_MODEL_TIER)"),
		tag:            fl.String("tag", "", "görev etiketi: architecture|security; güçlü modeli seçtirir"),
		noSubAgents:    fl.Bool("no-subagents", false, "alt ajan başlatan spawn_subagent aracını kapat"),
		tokenBudget:    fl.Int("token-budget", envInt("AGENTD_TOKEN_BUDGET", autoTokenBudget), fmt.Sprintf("oturum başına en fazla token (prompt+completion, sağlayıcı ile tahminin büyüğü sayılır); 0: sınırsız, -1: yalnızca yerel model kullanılıyorsa %d, yoksa %d (env AGENTD_TOKEN_BUDGET)", agent.DefaultLocalTokenBudget, agent.DefaultTokenBudget)),
		subAgentTokens: fl.Int("subagent-tokens", envInt("AGENTD_SUBAGENT_TOKENS", engine.DefaultSubAgentTokens), "bir alt ajanın ya da plan görevinin en fazla token'ı; --token-budget'ı aşamaz (env AGENTD_SUBAGENT_TOKENS)"),
		contextTokens:  fl.Int("context-tokens", envInt("AGENTD_CONTEXT_TOKENS", defaultContextTokens), "modelin bağlam penceresi (token); %75'inde eski adımlar özetlenir, 0: kapalı (env AGENTD_CONTEXT_TOKENS)"),
		logDir:         fl.String("log-dir", dataPath("logs"), "kırpılan araç çıktılarının tam halinin yazıldığı dizin (boş: yazılmaz)"),
		auditPath:      fl.String("audit-log", dataPath("audit.jsonl"), "JSONL audit log dosyası (boş: kapalı)"),
		dbPath:         fl.String("db", envOr("AGENTD_DB_PATH", dataPath("agatha.db")), "SQLite veritabanı (boş: kapalı; env AGENTD_DB_PATH)"),
		logLevel:       fl.String("log-level", envOr("AGENTD_LOG_LEVEL", "info"), "log seviyesi: debug|info|warn|error (env AGENTD_LOG_LEVEL)"),
		nodesConfig:    fl.String("nodes-config", envOr("AGENTD_NODES_CONFIG", dataPath("nodes.json")), "uzak SSH makineleri (yoksa remote_exec kapalı; env AGENTD_NODES_CONFIG)"),
		pluginsDir:     pluginsFlag(fl),
		mcpConfig:      fl.String("mcp-config", envOr("AGENTD_MCP_CONFIG", dataPath("mcp.json")), "MCP sunucu yapılandırması (yoksa MCP kapalı; env AGENTD_MCP_CONFIG). Her oturum kendi sunucu süreçlerini açar"),
	}
}

// services, ortak bayraklarla açılan kaynaklardır.
type services struct {
	logger *slog.Logger
	audit  *audit.Logger
	store  *store.Store // nil: --db boş
	mcp    *mcp.Config
	nodes  *node.Config
	apiKey string
	limit  llm.Semaphore
	strong *agent.StrongModel // nil: yönlendirme kapalı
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
	strong, err := c.strong()
	if err != nil {
		fmt.Fprintln(out, err)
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
	if s.strong = strong; strong != nil {
		if strong.Limit == nil { // aynı sunucu
			strong.Limit, strong.APIKey = s.limit, s.apiKey
		}
		if !llm.IsLocal(strong.BaseURL) && *c.tier != string(router.LocalOnly) {
			s.logger.Warn("güçlü model uzak bir sunucuda; seçildiğinde konuşma ve okunan dosyalar oraya gönderilir", "adres", strong.BaseURL)
		}
	}
	if s.mcp, err = mcp.Load(*c.mcpConfig); err != nil {
		s.logger.Error("MCP yapılandırması okunamadı", "err", err)
		return nil, 1
	}
	if s.nodes, err = node.Load(*c.nodesConfig); err != nil {
		s.logger.Error("uzak makine yapılandırması okunamadı", "err", err)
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

// strong, güçlü model bayraklarını doğrular; model verilmemişse nil döner.
// Limit'i boş bir sonuç, --ollama-url ile aynı sunucu demektir.
func (c *commonFlags) strong() (*agent.StrongModel, error) {
	if err := errors.Join(router.ValidateMode(*c.tier), router.ValidateTag(*c.tag)); err != nil {
		return nil, err
	}
	claudeAPI := *c.strongProvider == providerAnthropic
	switch {
	case !claudeAPI && *c.strongProvider != providerOpenAI:
		return nil, fmt.Errorf("geçersiz strong-provider %q (geçerli: %s|%s)", *c.strongProvider, providerOpenAI, providerAnthropic)
	case *c.strongEffort != "" && !claudeAPI:
		return nil, errors.New("--strong-effort yalnızca --strong-provider anthropic ile kullanılır")
	case *c.strongEffort != "" && !slices.Contains(claudeEfforts, *c.strongEffort):
		return nil, fmt.Errorf("geçersiz strong-effort %q (geçerli: %s)", *c.strongEffort, strings.Join(claudeEfforts, "|"))
	}
	if *c.strongModel == "" {
		if *c.tier == string(router.StrongOnly) || *c.strongURL != "" || claudeAPI {
			return nil, errors.New("--model-tier strong, --strong-url ve --strong-provider anthropic için --strong-model gerekir")
		}
		return nil, nil
	}
	m := &agent.StrongModel{BaseURL: *c.strongURL, Model: *c.strongModel, Breaker: agent.NewBreaker()}
	if claudeAPI {
		m.Anthropic, m.ReasoningEffort = true, *c.strongEffort
		m.BaseURL = cmp.Or(m.BaseURL, claude.DefaultBaseURL)
	} else if m.BaseURL == "" || strings.TrimRight(m.BaseURL, "/") == strings.TrimRight(*c.baseURL, "/") {
		m.BaseURL, m.ReasoningEffort = *c.baseURL, *c.reasoning
		return m, nil
	}
	u, err := url.Parse(m.BaseURL)
	if err != nil || u.Host == "" || u.Scheme != "https" && !(u.Scheme == "http" && llm.IsLocal(m.BaseURL)) {
		return nil, errors.New("--strong-url geçerli bir https adresi olmalı (http yalnızca yerel ağda)")
	}
	m.Limit = llm.NewSemaphore(llm.DefaultConcurrency(m.BaseURL))
	if name := *c.strongKeyEnv; name != "" {
		if m.APIKey = os.Getenv(name); m.APIKey == "" {
			return nil, fmt.Errorf("--strong-api-key-env: %s ortam değişkeni boş", name)
		}
	} else if claudeAPI {
		// Anahtar yoksa SDK "ant auth login" oturumuna bakar. O kimlik yalnızca
		// Anthropic'in kendi adresine gönderilir.
		if m.APIKey = os.Getenv("ANTHROPIC_API_KEY"); m.APIKey == "" && strings.TrimRight(m.BaseURL, "/") != claude.DefaultBaseURL {
			return nil, errors.New("--strong-url Anthropic'in kendi adresi değilse anahtar gerekir: --strong-api-key-env")
		}
	}
	return m, nil
}

// autoTokenBudget, bütçenin kullanılan modellere göre seçileceğini söyler.
const autoTokenBudget = -1

// budget, oturumun token bütçesidir. Verilen değer aynen geçerlidir; verilmemişse
// uzak (ücretli olabilen) bir modele gidebilen oturum küçük bütçeyle başlar.
// Bayrağın kendisi değişmez: bench aynı bayraklarla farklı modeller açar.
func (c *commonFlags) budget(strong *agent.StrongModel) int {
	if *c.tokenBudget >= 0 {
		return *c.tokenBudget
	}
	remoteStrong := strong != nil && *c.tier != string(router.LocalOnly) && !llm.IsLocal(strong.BaseURL)
	if remoteStrong || !llm.IsLocal(*c.baseURL) {
		return agent.DefaultTokenBudget
	}
	return agent.DefaultLocalTokenBudget
}

// options, oturum ayarlarının ortak kısmını doldurur.
func (c *commonFlags) options(s *services) agent.Options {
	return agent.Options{
		BaseURL: *c.baseURL, APIKey: s.apiKey, Model: *c.model, Timeout: *c.timeout,
		ContextTokens: *c.contextTokens, LogDir: *c.logDir, ReasoningEffort: *c.reasoning, TokenBudget: c.budget(s.strong), SubAgentTokens: *c.subAgentTokens, Retry: &retryPolicy,
		MCP: s.mcp, Plugins: *c.pluginsDir, Nodes: s.nodes, Version: Version, NoSubAgents: *c.noSubAgents, LLMLimit: s.limit,
		Store: s.store, Audit: s.audit, Logger: s.logger, Strong: s.strong, Tier: router.Mode(*c.tier), Tag: *c.tag,
	}
}

// withCommands, ortak işlemlere komutun kendi alt komutlarını ekler.
func withCommands(shared, own map[string][2]int) map[string][2]int {
	maps.Copy(own, shared)
	return own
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

// loadResume, --resume verildiyse oturumu yükler; workspace, model, hedef ve
// salt okunur kip kayıtlı oturumdan gelir. id boşsa nil döner. Oturum
// sürdürülemiyorsa nedenini loglar ve sıfırdan farklı çıkış kodu döner.
func (c *commonFlags) loadResume(ctx context.Context, svc *services, fl *flag.FlagSet, id string, workspace *string, readOnly *bool, goal *string) (*store.ResumeInfo, int) {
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
	if !flagSet(fl, "goal") {
		*goal = ri.Goal
	}
	if !flagSet(fl, "model") {
		*c.model = ri.Model
	}
	return &ri, 0
}
