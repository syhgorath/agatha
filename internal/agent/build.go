// Package agent, bir ajan oturumunun motorunu araçları, güvenlik katmanı,
// kalıcılık ve checkpoint'leriyle birlikte kurar. Tek seferlik CLI ve
// daemon aynı kurulumu kullanır.
package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/syhgorath/agatha/internal/audit"
	"github.com/syhgorath/agatha/internal/engine"
	"github.com/syhgorath/agatha/internal/events"
	"github.com/syhgorath/agatha/internal/events/types"
	gitpkg "github.com/syhgorath/agatha/internal/git"
	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/llm/claude"
	"github.com/syhgorath/agatha/internal/mcp"
	"github.com/syhgorath/agatha/internal/memory"
	"github.com/syhgorath/agatha/internal/node"
	"github.com/syhgorath/agatha/internal/plugin"
	"github.com/syhgorath/agatha/internal/proc"
	"github.com/syhgorath/agatha/internal/redact"
	"github.com/syhgorath/agatha/internal/router"
	"github.com/syhgorath/agatha/internal/security"
	"github.com/syhgorath/agatha/internal/store"
	"github.com/syhgorath/agatha/internal/tools"
	"github.com/syhgorath/agatha/internal/tools/fs"
	memtool "github.com/syhgorath/agatha/internal/tools/memory"
	"github.com/syhgorath/agatha/internal/tools/shell"
)

// CheckpointRetention, checkpoint referanslarının saklanma süresidir
// (policy.default.yaml: store.checkpoint_retention.max_age_days).
const CheckpointRetention = 7 * 24 * time.Hour

// Options, bir oturumun kurulum ayarlarıdır.
type Options struct {
	SessionID string
	ParentID  string // başka bir oturumun parçasıysa onun kimliği; listede ayrıca görünmez
	Workspace string // mutlak ya da göreli; çözümlenir

	BaseURL  string
	APIKey   string
	Model    string
	Timeout  time.Duration
	MaxSteps int
	Goal     string // doluysa oturum bu komut geçmeden bitmez
	ReadOnly bool   // true: edit_file ve bash_exec kapalı

	ContextTokens   int    // modelin bağlam penceresi; 0: sıkıştırma kapalı
	ReasoningEffort string // none|low|medium|high; "": gönderilmez (sunucu varsayılanı)
	TokenBudget     int    // oturum başına en fazla token; 0: sınırsız
	SubAgentTokens  int    // alt ajan (plan görevi) başına en fazla token; 0: varsayılan
	// Breaker, sağlayıcı devre kesicisidir; daemon tüm oturumlara aynısını verir.
	// nil: bu oturuma özel bir tane kurulur.
	Breaker *llm.Breaker
	// LLMLimit, sağlayıcıya aynı anda giden istekleri sınırlar; daemon tüm
	// oturumlara aynısını verir. nil: bu oturuma varsayılan sınır kurulur.
	LLMLimit llm.Semaphore
	// Strong, isteğe bağlı güçlü modeldir; nil: tüm çağrılar Model'e gider.
	Strong *StrongModel
	Tier   router.Mode // "": otomatik; yalnızca Strong varken etkilidir
	Tag    string      // yönlendirici için görev etiketi

	Retry  *llm.RetryPolicy // nil: llm.DefaultRetry
	LogDir string           // kırpılan çıktıların tam halinin yazıldığı dizin; "": yazılmaz
	// MCP, kullanıcının MCP sunucu yapılandırmasıdır; nil: MCP kapalı. Bu
	// workspace için tanımlı sunucular başlatılır, araçları kaydedilir.
	MCP *mcp.Config
	// Plugins, kullanıcının eklentiler dizinidir; "": eklentiler kapalı. Alt
	// ajanlar eklenti aracı kullanamaz.
	Plugins string
	// Nodes, kullanıcının uzak SSH makineleridir; nil: remote_exec yok. Alt
	// ajanlar ve salt okunur oturumlar uzak makineye erişemez.
	Nodes   *node.Config
	Version string // MCP sunucularına bildirilen istemci sürümü
	// NoSubAgents, spawn_subagent aracını kapatır.
	NoSubAgents bool

	Store    *store.Store // nil: kalıcılık kapalı
	Audit    *audit.Logger
	Approver security.Approver
	// Terminal doluysa kabuk komutlarının çıktısını çalışırken, redakte
	// edilmiş satırlar halinde alır. source boş: ana ajan; değilse alt ajan.
	Terminal func(source, line string)
	Bus      *events.Bus
	Logger   *slog.Logger
}

// StrongModel, yönlendiricinin zor adımlarda kullandığı modeldir. Breaker ve
// Limit oturumlar arasında paylaşılır.
type StrongModel struct {
	BaseURL, APIKey, Model, ReasoningEffort string
	Anthropic                               bool // OpenAI uyumlu değil, Anthropic Messages API'si
	Breaker                                 *llm.Breaker
	Limit                                   llm.Semaphore
}

// Session, kurulmuş bir oturumdur.
type Session struct {
	Engine    *engine.Engine
	Workspace string      // çözümlenmiş mutlak yol
	jobs      *shell.Jobs // nil: salt okunur
	close     []func()
}

// Run, isteği motora verir.
func (s *Session) Run(ctx context.Context, prompt string) (*engine.Result, error) {
	return s.Engine.Run(ctx, prompt)
}

// StopJob, arka plan işini kullanıcı adına durdurur; iş yoksa false döner.
func (s *Session) StopJob(id int) bool { return s.jobs != nil && s.jobs.Stop(id) }

// Close, oturumun kaynaklarını (kabuk) bırakır.
func (s *Session) Close() {
	for _, f := range s.close {
		f()
	}
}

// Build, seçeneklere göre oturumu kurar.
func Build(ctx context.Context, o Options) (*Session, error) {
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	// Kaynak (kabuk, git) açılmadan önce: aksi halde hata yolunda sızarlar.
	if err := llm.ValidateReasoningEffort(o.ReasoningEffort); err != nil {
		return nil, err
	}
	root, err := filepath.Abs(o.Workspace)
	if err != nil {
		return nil, fmt.Errorf("workspace çözümlenemedi: %w", err)
	}
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("workspace bir dizin değil: %s", root)
	}

	sess := &Session{Workspace: root}
	cfg := engine.Config{
		SessionID: o.SessionID, ParentID: o.ParentID, Workspace: root, Provider: "openai-compatible",
		MaxSteps: o.MaxSteps, Model: o.Model, Approver: o.Approver, Audit: o.Audit,
		Redactor: NewRedactor(o.APIKey, o.Strong), Tag: o.Tag,
		OwnerPID: os.Getpid(), Logger: o.Logger, ReadOnly: o.ReadOnly, Goal: strings.TrimSpace(o.Goal),
	}
	cfg.OwnerStarted, _ = proc.StartTime(cfg.OwnerPID)
	cfg.ContextTokens = o.ContextTokens
	cfg.Truncator = memory.NewTruncator(o.LogDir, o.SessionID)
	cfg.ProjectNotes = projectNotes(root, cfg.Redactor)
	if o.Store != nil {
		cfg.Store = o.Store
		cfg.ProjectMemory = projectMemory(ctx, o.Store, root, cfg.Redactor, o.Logger)
	}

	registry := tools.NewReadOnlyRegistry(root)
	var repo *gitpkg.Checkpointer // nil: git yok ya da oturum salt okunur
	if !o.ReadOnly {
		switch cp, err := gitpkg.New(ctx, root, o.SessionID); {
		case errors.Is(err, gitpkg.ErrNotRepo):
			o.Logger.Warn("workspace bir git deposunda değil; checkpoint ve geri alma kapalı")
		case err != nil:
			o.Logger.Warn("checkpoint kullanılamıyor", "err", err)
		default:
			cfg.Checkpointer, repo = cp, cp
			if n, err := cp.PruneWorktrees(ctx, gitpkg.WorktreeRetention); err != nil {
				o.Logger.Warn("eski alt ajan worktree'leri temizlenemedi", "err", err)
			} else if n > 0 {
				o.Logger.Info("çökmüş oturumlardan kalan alt ajan worktree'leri silindi", "count", n)
			}
			if n, err := cp.Prune(ctx, CheckpointRetention); err == nil && n > 0 {
				o.Logger.Debug("eski checkpoint'ler temizlendi", "count", n)
			}
		}
		registry = tools.NewWorkspaceRegistry(root)
		bash := newShell(root, "", o.Terminal, cfg.Redactor)
		sess.close = append(sess.close, func() { bash.Close() })
		registry.Register(bash)
		// Alt ajanların arka plan işi yoktur: kopyaları iş bitince silinir.
		bash.Jobs = &shell.Jobs{}
		if o.Terminal != nil {
			bash.Jobs.Output = func(id int) func(string, bool) {
				return redactedLines(fmt.Sprintf("arka plan %d", id), o.Terminal, cfg.Redactor)
			}
		}
		if o.Bus != nil {
			bash.Jobs.Changed = func(running []types.Job) {
				for i := range running {
					running[i].Command, _ = cfg.Redactor.Redact(running[i].Command)
				}
				_ = o.Bus.Publish(context.Background(), types.Envelope{SessionID: o.SessionID, TraceID: o.SessionID, Version: 1,
					Timestamp: time.Now().UTC(), Kind: types.KindJobsChanged, Payload: types.JobsChanged{Running: running}})
			}
		}
		sess.jobs = bash.Jobs
		sess.close = append(sess.close, func() { bash.Jobs.Close() })
		registry.Register(bash.Jobs)
		if nodes := o.Nodes.ForWorkspace(root); len(nodes) > 0 {
			remote := newRemote(nodes, o.Terminal, cfg.Redactor)
			sess.close = append(sess.close, func() { remote.Close() })
			registry.Register(remote)
		}
		if o.Store != nil {
			registry.Register(&memtool.RememberTool{Store: o.Store, Workspace: root, SessionID: o.SessionID, Redactor: cfg.Redactor})
		}
	}

	if servers := o.MCP.ForWorkspace(root); len(servers) > 0 {
		set, errs := mcp.Open(ctx, servers, mcp.OpenOptions{Dir: root, DefaultTimeout: o.MCP.Timeout(),
			ClientVersion: o.Version, Logger: o.Logger, Redactor: cfg.Redactor, ReadOnly: o.ReadOnly})
		for _, err := range errs {
			text, _ := cfg.Redactor.Redact(err.Error())
			o.Logger.Warn("MCP sunucusu açılamadı; araçları bu oturumda kullanılamaz", "err", text)
		}
		sess.close = append(sess.close, set.Close)
		for _, t := range set.Tools {
			registry.Register(t)
		}
		for _, srv := range set.Servers {
			o.Logger.Debug("MCP sunucusu hazır", "server", srv.Name())
		}
		if len(set.Tools) > 0 {
			o.Logger.Info("MCP araçları eklendi", "servers", len(set.Servers), "tools", len(set.Tools))
		}
	}

	for _, t := range plugin.Open(o.Plugins, root, plugin.OpenOptions{Logger: o.Logger, Redactor: cfg.Redactor, ReadOnly: o.ReadOnly}) {
		registry.Register(t)
	}

	client := llm.NewClient(o.BaseURL, o.APIKey, o.Model, o.Timeout)
	client.ReasoningEffort = o.ReasoningEffort
	breaker := o.Breaker
	if breaker == nil {
		breaker = NewBreaker()
	}
	retry := llm.DefaultRetry
	if o.Retry != nil {
		retry = *o.Retry
	}
	limit := o.LLMLimit
	if limit == nil {
		limit = llm.NewSemaphore(llm.DefaultConcurrency(o.BaseURL))
	}
	onRetry := func(attempt int, wait time.Duration, err error) {
		text, _ := cfg.Redactor.Redact(err.Error())
		o.Logger.Warn("model isteği başarısız; yeniden denenecek", "deneme", fmt.Sprintf("%d/%d", attempt+1, retry.MaxAttempts),
			"bekleme", wait, "hata", text)
		if o.Audit != nil {
			o.Audit.Log(audit.Record{SessionID: o.SessionID, Event: audit.EventLLMRetry, Step: attempt, Error: text,
				Detail: fmt.Sprintf("retry in %s", wait)})
		}
	}
	var provider llm.Provider = &llm.Resilient{Inner: client, Retry: retry, Breaker: breaker, Limit: limit, OnRetry: onRetry}
	if o.Strong != nil {
		provider = newRouter(o, provider, retry, onRetry, cfg.Redactor)
	}
	cfg.TokenBudget, cfg.SubAgentTokens = o.TokenBudget, o.SubAgentTokens
	sess.Engine = engine.New(provider, registry, o.Bus, cfg)
	if !o.NoSubAgents {
		spawn := engine.NewSpawnTool(sess.Engine, tools.NewReadOnlyRegistry(root))
		if repo != nil {
			spawn.Write = &engine.WriteSupport{Git: repo, Tools: func(root string) (engine.Executor, func()) {
				r, bash := tools.NewWorkspaceRegistry(root), newShell(root, "alt ajan", o.Terminal, cfg.Redactor)
				r.Register(bash)
				return r, func() { bash.Close() }
			}}
			registry.Register(engine.NewApplyTool(sess.Engine, repo))
		}
		registry.Register(spawn)
	}
	return sess, nil
}

// newRouter, yerel sağlayıcıyı güçlü modelle birleştirir.
func newRouter(o Options, local llm.Provider, retry llm.RetryPolicy, onRetry func(int, time.Duration, error), red *redact.Redactor) *router.Router {
	st := o.Strong
	var client llm.Provider
	if st.Anthropic {
		client = claude.New(st.BaseURL, st.APIKey, st.Model, st.ReasoningEffort, o.Timeout)
	} else {
		c := llm.NewClient(st.BaseURL, st.APIKey, st.Model, o.Timeout)
		c.ReasoningEffort = st.ReasoningEffort
		client = c
	}
	r := &router.Router{Mode: o.Tier, Local: router.Model{Provider: local, Name: o.Model},
		Strong: router.Model{Name: st.Model, Provider: &llm.Resilient{Inner: client, Retry: retry, Breaker: st.Breaker, Limit: st.Limit, OnRetry: onRetry}},
		OnRoute: func(model, reason string, fallback error) {
			if fallback != nil {
				text, _ := red.Redact(fallback.Error())
				o.Logger.Warn("model yanıt vermedi; diğer model deneniyor", "model", model, "hata", text)
				return
			}
			o.Logger.Info("güçlü model seçildi", "model", model, "neden", reason)
		}}
	if r.Mode == "" {
		r.Mode = router.Auto
	}
	if !llm.IsLocal(st.BaseURL) {
		r.Redact = func(s string) string { out, _ := red.Redact(s); return out }
	}
	return r
}

// newShell, bash_exec aracını kurar ve istenirse çıktısını canlı iletir.
func newShell(root, source string, terminal func(source, line string), r *redact.Redactor) *shell.BashTool {
	bash := shell.New(root)
	if terminal != nil {
		bash.Output = redactedLines(source, terminal, r)
	}
	return bash
}

// newRemote, remote_exec aracını kurar; canlı çıktı düğümün adıyla iletilir.
func newRemote(nodes []node.Node, terminal func(source, line string), r *redact.Redactor) *shell.RemoteTool {
	t := &shell.RemoteTool{Nodes: nodes, Policy: security.NewEngine()}
	if terminal != nil {
		out := map[string]func(string, bool){}
		for _, n := range nodes {
			out[n.Name] = redactedLines("uzak "+n.Name, terminal, r)
		}
		t.Output = func(node, text string, done bool) { out[node](text, done) }
	}
	return t
}

// redactedLines, canlı çıktıyı satır satır ve maskelenmiş olarak iletir.
func redactedLines(source string, terminal func(source, line string), r *redact.Redactor) func(text string, done bool) {
	s := &redact.Stream{Redactor: r}
	return func(text string, done bool) {
		lines := s.Write(text)
		if done {
			lines = append(lines, s.Flush()...)
		}
		for _, l := range lines {
			terminal(source, l)
		}
	}
}

// NewBreaker, varsayılan ayarlı sağlayıcı devre kesicisidir
// (docs/specs/configuration-schema.md: 3 hata, 60 sn).
func NewBreaker() *llm.Breaker { return llm.NewBreaker(3, 60*time.Second) }

// Oturum başına varsayılan token bütçeleri (docs/specs/configuration-schema.md:
// session_max_tokens). Yerel modelde token ücretsizdir, bedeli yalnızca
// süredir: altı paketlik ölçümde yedi koşunun üçü 100.000'i aşarak bitti.
const (
	DefaultTokenBudget      = 100000
	DefaultLocalTokenBudget = 200000
)

// MaxMemoryNotes, yeni bir oturuma verilen en fazla proje hafızası notudur (en yeniler).
const MaxMemoryNotes = 20

// projectMemory, workspace'in son notlarını modele verilecek metne çevirir.
// Notlar kaydedilirken redakte edilmiştir; eski kayıtlar için yeniden redakte edilir.
func projectMemory(ctx context.Context, st *store.Store, root string, r *redact.Redactor, logger *slog.Logger) string {
	notes, err := st.ListMemory(ctx, root, MaxMemoryNotes)
	if err != nil {
		logger.Warn("proje hafızası okunamadı", "err", err)
		return ""
	}
	var b strings.Builder
	for _, n := range notes {
		text, _ := r.Redact(n.Note)
		fmt.Fprintf(&b, "- [%s, %s] %s\n", n.ID, n.CreatedAt.Local().Format("2006-01-02"), text)
	}
	return b.String()
}

// maxProjectNotes, AGENT.md'den modele eklenen en fazla bayttır.
const maxProjectNotes = 8 * 1024

// projectNotes, workspace kökündeki AGENT.md (yoksa AGENTS.md) dosyasını
// okur, kısaltır ve redakte eder. Dosya repo içeriğidir: motor onu güvenilmez
// veri zarfıyla ekler, sistem talimatı yetkisi vermez.
func projectNotes(root string, r *redact.Redactor) string {
	for _, name := range []string{"AGENT.md", "AGENTS.md"} {
		path, err := fs.ResolveInRoot(root, name)
		if err != nil {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil || len(data) == 0 {
			continue
		}
		notes := string(data)
		if len(notes) > maxProjectNotes {
			notes = notes[:maxProjectNotes] + fmt.Sprintf("\n… (%s %d bayttan kısaltıldı)", name, len(data))
		}
		notes, _ = r.Redact(notes)
		return notes
	}
	return ""
}

// NewRedactor, bilinen sır biçimlerini ve bu süreçteki API anahtarlarını maskeler.
func NewRedactor(apiKey string, strong *StrongModel) *redact.Redactor {
	extra := ""
	if strong != nil {
		extra = strong.APIKey
	}
	return redact.New(apiKey, extra, os.Getenv("OPENAI_API_KEY"), os.Getenv("ANTHROPIC_API_KEY"), os.Getenv("ANTHROPIC_AUTH_TOKEN"))
}
