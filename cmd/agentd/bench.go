package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/syhgorath/agatha/internal/agent"
	"github.com/syhgorath/agatha/internal/bench"
	"github.com/syhgorath/agatha/internal/engine"
	"github.com/syhgorath/agatha/internal/events"
	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/security"
)

// runBench, gömülü işleri gerçek modelle çalıştırır, sonucu gizli testlerle
// puanlar ve önceki sürümün sonucuyla yan yana yazar. Kullanıcının projesine,
// veritabanına ve MCP/SSH ayarlarına dokunmaz; her koşu geçici bir dizindedir.
func runBench(ctx context.Context, args []string, env runEnv) int {
	fl := flag.NewFlagSet("agentd bench", flag.ContinueOnError)
	fl.SetOutput(env.stderr)
	c := addCommonFlags(fl)
	models := fl.String("models", "", "karşılaştırılacak ayarlar, virgülle; a+b: --model a --strong-model b. Boş: --model ve --strong-model")
	tasks := fl.String("tasks", "", "çalıştırılacak işler, virgülle; boş: hepsi")
	runs := fl.Int("runs", 1, "her iş ve ayar için koşu sayısı; modeller aynı işte farklı sonuç verebilir, karar için en az 3")
	limit := fl.Duration("limit", 15*time.Minute, "tek bir koşunun en uzun süresi")
	label := fl.String("label", Version, "sonuçların geçmişteki etiketi; karşılaştırma farklı etiketler arasındadır")
	history := fl.String("history", dataPath("bench.jsonl"), "sonuç geçmişi (boş: yazılmaz)")
	remote := fl.Bool("remote", false, "yerel ağ dışındaki bir model sunucusuna izin ver (ücretli olabilir)")
	fl.Usage = func() {
		fmt.Fprint(env.stderr, "Kullanım: agentd bench [--models qwen3:8b,qwen3:14b,qwen3:8b+qwen3:14b] [--tasks ad,ad] [--runs n]\n\n"+
			"Gerçek modelle ölçer: gömülü işleri geçici dizinlerde yaptırır, sonucu testlerle puanlar.\n"+
			"Dosya düzenlemeleri ve proje içindeki go test/vet/build/run ile gofmt sorulmadan onaylanır, gerisi reddedilir.\n\nİşler:\n")
		for _, t := range bench.Tasks {
			fmt.Fprintf(env.stderr, "  %-11s %s\n", t.Name, t.About)
		}
		fmt.Fprint(env.stderr, "\nBayraklar:\n")
		fl.PrintDefaults()
	}
	if err := fl.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	chosen, err := chooseTasks(*tasks)
	switch {
	case err != nil:
	case fl.NArg() > 0:
		err = fmt.Errorf("beklenmeyen argüman: %s", fl.Arg(0))
	case *runs < 1:
		err = errors.New("--runs en az 1 olmalı")
	case *limit <= 0:
		err = errors.New("--limit sıfırdan büyük olmalı")
	}
	for _, name := range []string{"go", "git"} {
		if _, look := exec.LookPath(name); err == nil && look != nil {
			err = fmt.Errorf("ölçüm için %s gerekir ama bulunamadı", name)
		}
	}
	if err != nil {
		fmt.Fprintln(env.stderr, err)
		return 2
	}
	if !flagSet(fl, "timeout") {
		*c.timeout = 5 * time.Minute // büyük yerel modeller 2 dakikayı aşabiliyor
	}
	if !flagSet(fl, "log-level") {
		*c.logLevel = "error"
	}
	*c.mcpConfig, *c.nodesConfig, *c.pluginsDir = "", "", ""

	setups := []string{*c.model}
	if *c.strongModel != "" {
		setups[0] += "+" + *c.strongModel
	}
	if *models != "" {
		setups = splitList(*models)
	}
	use := func(setup string) {
		if *models == "" {
			return
		}
		var strong bool
		*c.model, *c.strongModel, strong = strings.Cut(setup, "+")
		if !strong { // ortamdaki güçlü model ayarı tek modelli ayara karışmasın
			*c.strongURL, *c.strongProvider, *c.strongEffort, *c.strongKeyEnv = "", providerOpenAI, "", ""
		}
	}
	// Eksik bir model saatler süren ölçümün ortasında değil başında görülsün.
	saved := *c.strongURL
	provider, effort, keyEnv := *c.strongProvider, *c.strongEffort, *c.strongKeyEnv
	restore := func() {
		*c.strongURL, *c.strongProvider, *c.strongEffort, *c.strongKeyEnv = saved, provider, effort, keyEnv
	}
	for _, s := range setups {
		restore()
		use(s)
		if err := c.benchReady(ctx, *remote); err != nil {
			fmt.Fprintf(env.stderr, "%s: %v\n", s, err)
			return 1
		}
	}

	old := []bench.Result{}
	if *history != "" {
		if old, err = bench.Load(*history); err != nil {
			fmt.Fprintln(env.stderr, "geçmiş okunamadı:", err)
			return 1
		}
	}
	base, err := os.MkdirTemp("", "agentd-bench-*")
	if err == nil {
		base, err = filepath.EvalSymlinks(base)
	}
	if err != nil {
		fmt.Fprintln(env.stderr, err)
		return 1
	}
	total := len(setups) * len(chosen) * *runs
	fmt.Fprintf(env.stdout, "%s: %d iş, %d ayar, %d koşu; toplam %d, her biri en fazla %s\n\n", *label, len(chosen), len(setups), *runs, total, *limit)

	var results []bench.Result
	code, kept := 0, false
	// Ayar dışta: yerel sunucu her model değişiminde modeli yeniden yükler.
loop:
	for _, s := range setups {
		restore()
		use(s)
		for run := 1; run <= *runs; run++ {
			for _, t := range chosen {
				fmt.Fprintf(env.stdout, "[%d/%d] %s, %s … ", len(results)+1, total, t.Name, s)
				dir := filepath.Join(base, fmt.Sprintf("%s-%s-%d", strings.NewReplacer("/", "_", ":", "_").Replace(s), t.Name, run))
				r, err := c.benchOne(ctx, t, dir, *limit, env.stderr)
				if ctx.Err() != nil {
					fmt.Fprintln(env.stdout, "kesildi")
					code = 130
					break loop
				}
				if err == nil && r.Calls == 0 {
					err = errors.New(cmp.Or(strings.Join(r.Notes, "; "), "model hiç çağrılmadı"))
				}
				if err != nil { // modelin değil, düzeneğin hatası: sonuç sayılmaz
					fmt.Fprintf(env.stdout, "ölçülemedi\n")
					fmt.Fprintln(env.stderr, err)
					code, kept = 1, true
					break loop
				}
				r.Label, r.Setup = *label, s
				results = append(results, r)
				fmt.Fprintln(env.stdout, benchLine(r))
				if *history != "" {
					if err := bench.Append(*history, r); err != nil {
						fmt.Fprintln(env.stderr, "geçmişe yazılamadı:", err)
						*history = ""
					}
				}
				if r.OK() {
					_ = os.RemoveAll(dir)
				} else {
					kept = true
				}
			}
		}
	}
	benchTable(env.stdout, results, old)
	if kept {
		fmt.Fprintf(env.stdout, "\nBitmeyen koşuların dosyaları ve audit logları: %s\n", base)
	} else {
		_ = os.RemoveAll(base)
	}
	return code
}

func splitList(s string) (out []string) {
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

func chooseTasks(names string) ([]bench.Task, error) {
	if names == "" {
		return bench.Tasks, nil
	}
	var out []bench.Task
	for _, name := range splitList(names) {
		i := slices.IndexFunc(bench.Tasks, func(t bench.Task) bool { return t.Name == name })
		if i < 0 {
			return nil, fmt.Errorf("bilinmeyen iş %q (işler: agentd bench -h)", name)
		}
		out = append(out, bench.Tasks[i])
	}
	if len(out) == 0 {
		return nil, errors.New("--tasks boş")
	}
	return out, nil
}

// benchReady, ayarın kullanılabildiğini ve haber vermeden para harcamayacağını denetler.
func (c *commonFlags) benchReady(ctx context.Context, remote bool) error {
	strong, err := c.strong()
	if err != nil {
		return err
	}
	if *c.model == "" {
		return errors.New("model adı boş")
	}
	if !remote && (!llm.IsLocal(*c.baseURL) || strong != nil && !llm.IsLocal(strong.BaseURL)) {
		return errors.New("model sunucusu yerel ağda değil; ölçüm çok sayıda istek gönderir ve ücretli olabilir. İstiyorsan --remote ekle")
	}
	var out bytes.Buffer
	r := &report{w: &out}
	c.checkModel(ctx, r)
	c.checkStrong(ctx, r)
	if r.errors > 0 {
		return errors.New("hazır değil\n" + strings.TrimSpace(out.String()))
	}
	return nil
}

// benchOne, tek bir işi dir altında yaptırıp puanlar. Hata, sonucun modelle
// ilgisi olmadığını söyler (ör. sunucu kapandı).
func (c *commonFlags) benchOne(ctx context.Context, t bench.Task, dir string, limit time.Duration, stderr io.Writer) (bench.Result, error) {
	res := bench.Result{Time: time.Now().UTC().Truncate(time.Second), Task: t.Name}
	ws, auditLog := filepath.Join(dir, "proje"), filepath.Join(dir, "audit.jsonl")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		return res, err
	}
	if err := t.Setup(ws); err != nil {
		return res, err
	}
	// Gerçek kullanımdaki gibi bir git deposu: checkpoint ve kod yazan alt ajan açık.
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"commit", "-q", "--no-verify", "-m", "başlangıç"}} {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "user.name=agentd", "-c", "user.email=agentd@localhost", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = ws
		if out, err := cmd.CombinedOutput(); err != nil {
			return res, fmt.Errorf("git %s: %w: %s", args[0], err, bytes.TrimSpace(out))
		}
	}
	*c.dbPath, *c.auditPath, *c.logDir = filepath.Join(dir, "a.db"), auditLog, filepath.Join(dir, "logs")
	svc, code := c.open(ctx, stderr)
	if svc == nil {
		return res, fmt.Errorf("oturum açılamadı (kod %d)", code)
	}
	defer svc.Close()

	approver := &benchApprover{}
	o := c.options(svc)
	o.SessionID, o.Workspace, o.Approver, o.Bus = newSessionID(), ws, approver, events.NewBus()
	sess, err := agent.Build(ctx, o)
	if err != nil {
		return res, err
	}
	runCtx, cancel := context.WithTimeout(ctx, limit)
	start := time.Now()
	out, runErr := sess.Engine.Run(runCtx, t.Prompt)
	res.Seconds = int(time.Since(start).Round(time.Second).Seconds())
	expired := runCtx.Err() != nil
	cancel()
	sess.Close()
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	var api *llm.APIError
	var down *llm.TransportError
	switch {
	case expired:
		res.Notes = append(res.Notes, "süre doldu")
	case errors.As(runErr, &api), errors.As(runErr, &down), errors.Is(runErr, llm.ErrCircuitOpen):
		// Yavaş model de böyle görünür; sunucu ayaktaysa sonuç modelindir.
		if err := c.benchReady(ctx, true); err != nil {
			return res, errors.Join(runErr, err)
		}
		res.Notes = append(res.Notes, "model yanıt vermedi")
	case errors.Is(runErr, engine.ErrTokenBudget):
		res.Notes = append(res.Notes, "token bütçesi bitti")
	case errors.Is(runErr, engine.ErrMaxSteps):
		res.Notes = append(res.Notes, "adım sınırına takıldı")
	case runErr != nil:
		res.Notes = append(res.Notes, "yarıda kaldı: "+runErr.Error())
	case out.Warning != "":
		res.Notes = append(res.Notes, "doğrulamadan bitirdi")
	}
	if res.Denied = approver.denied; res.Denied > 0 {
		res.Notes = append(res.Notes, fmt.Sprintf("%d istek reddedildi", res.Denied))
	}
	if res.Stats, err = bench.ReadStats(auditLog); err != nil {
		return res, err
	}
	var notes []string
	res.Passed, res.Total, notes, err = t.Grade(ctx, ws)
	res.Notes = append(res.Notes, notes...)
	return res, err
}

// benchApprover, başında kimse olmayan ölçümde kullanıcının yerine karar verir:
// geçici projedeki düzenlemeler ve bench.AllowCommand'ın tanıdığı komutlar.
type benchApprover struct{ denied int }

func (a *benchApprover) Approve(_ context.Context, reqs []security.ApprovalRequest) ([]security.Response, error) {
	out := security.All(len(reqs), security.VerdictDeny)
	for i, r := range reqs {
		switch {
		case r.Tool == "edit_file", r.Tool == "apply_subagent_changes",
			r.Tool == "bash_exec" && bench.AllowCommand(r.EditValue):
			out[i].Verdict = security.VerdictApprove
		default:
			a.denied++
		}
	}
	return out, nil
}

func benchLine(r bench.Result) string {
	mark := "✗"
	if r.OK() {
		mark = "✓"
	}
	s := fmt.Sprintf("%s %d sn, %d çağrı, %d token", mark, r.Seconds, r.Calls, r.Tokens)
	if r.Total > 1 {
		s += fmt.Sprintf(", %d/%d paket", r.Passed, r.Total)
	}
	if r.EditErrors > 0 {
		s += fmt.Sprintf(", %d hatalı düzenleme", r.EditErrors)
	}
	if len(r.Notes) > 0 {
		s += " (" + strings.Join(r.Notes, "; ") + ")"
	}
	return s
}

// benchTable, özeti ve varsa önceki etiketin sonucunu yazar.
func benchTable(w io.Writer, results, old []bench.Result) {
	if len(results) == 0 {
		return
	}
	score := func(s bench.Summary) string {
		t := fmt.Sprintf("%d/%d", s.OK, s.Runs)
		if s.Total > s.Runs {
			t += fmt.Sprintf(" (%d/%d paket)", s.Passed, s.Total)
		}
		return t
	}
	fmt.Fprintln(w)
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "İŞ\tAYAR\tBİTEN\tORT. SÜRE\tORT. TOKEN\tÖNCEKİ")
	few := false
	for _, s := range bench.Summarize(results) {
		prev := "-"
		if p, ok := bench.Previous(old, s); ok {
			prev = fmt.Sprintf("%s, %d sn, %s", score(p), p.Seconds, p.Label)
			few = few || p.Runs < 3 || s.Runs < 3
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d sn\t%d\t%s\n", s.Task, s.Setup, score(s), s.Seconds, s.Tokens, prev)
	}
	tw.Flush()
	if few {
		fmt.Fprintln(w, "\nKoşu sayısı az: fark şans olabilir. Karar vermeden önce iki sürümü de --runs 3 ile ölç.")
	}
}
