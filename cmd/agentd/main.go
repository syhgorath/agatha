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

	"github.com/syhgorath/agatha/internal/agent"
	"github.com/syhgorath/agatha/internal/daemon"
	"github.com/syhgorath/agatha/internal/engine"
	"github.com/syhgorath/agatha/internal/events"
	"github.com/syhgorath/agatha/internal/events/types"
	"github.com/syhgorath/agatha/internal/llm"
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
		case "plan":
			return runPlan(ctx, args[1:], env)
		case "council":
			return runCouncil(ctx, args[1:], env)
		case "tui":
			return runTUI(ctx, args[1:], env)
		case "mcp":
			return runMCP(ctx, args[1:], env)
		case "plugin":
			return runPlugin(ctx, args[1:], env)
		case "doctor":
			return runDoctor(ctx, args[1:], env)
		case "bench":
			return runBench(ctx, args[1:], env)
		case "service":
			return runService(args[1:], env)
		}
	}
	// Tek başına "version" ya da "help" bir istek değildir; ajan başlatılmaz.
	if len(args) == 1 && (args[0] == "version" || args[0] == "help") {
		args = []string{"--" + args[0]}
	}
	stdout, stderr := env.stdout, env.stderr
	fl := flag.NewFlagSet("agentd", flag.ContinueOnError)
	fl.SetOutput(stderr)
	fl.Usage = func() {
		fmt.Fprintf(stderr, "Kullanım: agentd [bayraklar] \"<istek>\"\n"+
			"         agentd tui [bayraklar] [\"<istek>\"]   (bölünmüş ekran: sohbet, onaylar ve canlı terminal)\n"+
			"         agentd --daemon \"<istek>\"     (isteği arka plandaki daemon'a gönder)\n"+
			"         agentd serve [--web] | sessions | attach <oturum> | cancel <oturum>\n"+
			"         agentd --resume <oturum> [\"ek talimat\"]   (kesilmiş oturumu sürdür)\n"+
			"         agentd council new \"<konu>\" | say | decide | lock ...   (kod yazmadan önce tartış; ayrıntı: agentd council -h)\n"+
			"         agentd plan new \"<istek>\" | show | approve | run ...   (isteği görevlere böl; ayrıntı: agentd plan -h)\n"+
			"         agentd memory [--workspace dizin] list | forget <id> | clear --yes   (proje hafızası)\n"+
			"         agentd mcp [--workspace dizin] list   (bu workspace'te açılan MCP sunucuları ve araçları)\n"+
			"         agentd plugin list | new <ad> | add <klasör> | enable | disable | run | remove   (kendi araçların; ayrıntı: agentd plugin -h)\n"+
			"         agentd doctor [--workspace dizin]   (kurulumu denetle: model, araçlar, dosyalar)\n"+
			"         agentd bench [--models a,b,a+b] [--runs n]   (gerçek modelle ölç ve önceki sürümle karşılaştır)\n"+
			"         agentd version   (sürümü yazdır)\n"+
			"         agentd service [serve bayrakları]   (oturum açılınca başlatan launchd/systemd dosyasını yazdır)\n"+
			"         agentd checkpoints [--workspace dizin]\n"+
			"         agentd rollback [--workspace dizin] [--yes] <ref>\n\nBayraklar:\n")
		fl.PrintDefaults()
	}

	common := addCommonFlags(fl)
	workspace := fl.String("workspace", ".", "ajanın erişebileceği çalışma dizini (workspace root)")
	maxSteps := fl.Int("max-steps", 0, "en fazla model çağrısı; 0: 15, dosyalar değişmeye devam ettikçe 45 adıma kadar uzar")
	readOnly := fl.Bool("read-only", false, "yalnızca okuma araçları (edit_file ve bash_exec kapalı)")
	goal := fl.String("goal", "", "kalıcı hedef: oturum bu komut geçmeden bitmez, ör. \"go test ./...\" (onay sorulmadan çalışır)")
	showVersion := fl.Bool("version", false, "sürümü yazdır ve çık")
	useDaemon := fl.Bool("daemon", false, "isteği çalışan daemon'a gönder (agentd serve)")
	socket := fl.String("socket", defaultSocket(), "daemon soketi (env AGENTD_SOCKET_PATH)")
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
		return runSubmit(ctx, *socket, daemon.Message{Type: daemon.TypeResume, SessionID: *resumeID, Prompt: prompt, Goal: *goal}, env)
	}
	if *useDaemon {
		root, err := filepath.Abs(*workspace)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		m := ""
		if flagSet(fl, "model") {
			m = *common.model
		}
		return runSubmit(ctx, *socket, daemon.Message{Prompt: prompt, Workspace: root, Model: m,
			ReadOnly: *readOnly, MaxSteps: *maxSteps, Goal: *goal}, env)
	}

	logOut := &heldWriter{w: stderr}
	svc, code := common.open(ctx, logOut)
	if svc == nil {
		return code
	}
	defer svc.Close()
	logger, sessionID := svc.logger, newSessionID()

	resume, code := common.loadResume(ctx, svc, fl, *resumeID, workspace, readOnly, goal)
	if code != 0 {
		return code
	}
	if resume != nil {
		sessionID = resume.ID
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

	o := common.options(svc)
	o.SessionID, o.Workspace, o.MaxSteps, o.ReadOnly = sessionID, *workspace, *maxSteps, *readOnly
	o.Approver, o.Bus, o.Goal = approver, bus, *goal
	sess, err := agent.Build(ctx, o)
	if err != nil {
		logger.Error(err.Error())
		return 1
	}
	defer sess.Close()
	eng, root := sess.Engine, sess.Workspace

	logger.Info("agentd başlıyor", "version", Version, "session", sessionID, "model", *common.model, "url", *common.baseURL, "workspace", root,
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
	case errors.Is(err, engine.ErrGoalNotMet):
		fmt.Fprintln(stdout, res.Answer)
		logger.Error("hedef tutmadı", "err", err, "steps", res.Steps,
			"sürdürmek için", "agentd --resume "+sessionID)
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
