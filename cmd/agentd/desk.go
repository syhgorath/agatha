package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/syhgorath/agatha/internal/agent"
	"github.com/syhgorath/agatha/internal/council"
	"github.com/syhgorath/agatha/internal/daemon"
	"github.com/syhgorath/agatha/internal/engine"
	"github.com/syhgorath/agatha/internal/events"
	gitpkg "github.com/syhgorath/agatha/internal/git"
	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/planner"
	"github.com/syhgorath/agatha/internal/proc"
	"github.com/syhgorath/agatha/internal/reference"
	"github.com/syhgorath/agatha/internal/security"
	"github.com/syhgorath/agatha/internal/store"
)

// job, bir plan ya da konsey işleminin çalıştığı yerdir: terminal komutu ya da
// daemon oturumu. İşlemlerin kendisi ikisinde aynıdır.
type job struct {
	common *commonFlags
	svc    *services
	root   string // workspace, mutlak yol
	bus    *events.Bus
	logger *slog.Logger
	id     string // ilk motor oturumunun kimliği
	step   func(text string)

	// Yalnızca plan çalıştırırken.
	approver security.Approver
	// Yalnızca daemon'da.
	model    string
	breaker  *llm.Breaker
	terminal func(source, line string)
}

func (j *job) options() agent.Options {
	o := j.common.options(j.svc)
	o.SessionID, o.Workspace, o.Bus, o.Logger = j.id, j.root, j.bus, j.logger
	o.Model, o.Breaker, o.Terminal = cmp.Or(j.model, o.Model), j.breaker, j.terminal
	return o
}

// reader, projeyi yalnızca okuyan bir oturum kurup fn'e verir.
func (j *job) reader(ctx context.Context, change func(*agent.Options), fn func(*engine.Engine) error) error {
	o := j.options()
	o.ReadOnly, o.NoSubAgents, o.Tag = true, true, cmp.Or(o.Tag, llm.TagArchitecture)
	change(&o)
	sess, err := agent.Build(ctx, o)
	if err != nil {
		return err
	}
	defer sess.Close()
	return fn(sess.Engine)
}

// newPlan, isteği görevlere böldürür ve planı kaydeder; hiçbir şey çalışmaz.
func (j *job) newPlan(ctx context.Context, request string) (rec *store.PlanRecord, err error) {
	err = j.reader(ctx, func(*agent.Options) {}, func(e *engine.Engine) error {
		p, _, err := e.DraftPlan(ctx, request)
		if err != nil {
			return fmt.Errorf("plan yazılamadı: %w", err)
		}
		rec, err = j.svc.store.CreatePlan(ctx, j.root, p)
		return err
	})
	return rec, err
}

func planRunning(r *store.PlanRecord) bool {
	return r.OwnerPID != 0 && proc.Alive(r.OwnerPID, r.OwnerStarted)
}

// idlePlan, planı değiştirilmeye hazırlar; çalışan plana dokunulmaz.
func idlePlan(r *store.PlanRecord, retryFailed bool) error {
	if planRunning(r) {
		return fmt.Errorf("plan %s şu anda çalışıyor (pid %d); bitmesini bekle ya da durdur", r.ID, r.OwnerPID)
	}
	r.OwnerPID, r.OwnerStarted = 0, ""
	r.Plan.Requeue(retryFailed) // çökmüş bir koşudan BUILDING kalmış olabilir
	return nil
}

// planArgs, planı değiştiren işlemlerin en az ve en çok argüman sayısıdır.
var planArgs = map[string][2]int{"edit": {2, 99}, "remove": {1, 1}, "role": {2, 2}, "approve": {0, 99}, "done": {1, 1},
	"accept": {1, 1}, "unref": {2, 2}}

// changePlan, planda kullanıcının istediği değişikliği yapar ve kaydeder.
// note, kullanıcıya söylenecek bir şey varsa doludur.
func changePlan(ctx context.Context, st *store.Store, r *store.PlanRecord, op string, deep bool, args []string) (note string, err error) {
	if err := checkArgs(planArgs, op, args); err != nil {
		return "", err
	}
	if err := idlePlan(r, false); err != nil {
		return "", err
	}
	switch op {
	case "edit", "accept":
		var indirect []*planner.Node
		if op == "accept" {
			indirect, err = r.Plan.Accept(args[0], deep)
		} else {
			indirect, err = r.Plan.Edit(args[0], strings.Join(args[1:], " "), deep)
		}
		if len(indirect) > 0 {
			names := make([]string, len(indirect))
			for i, n := range indirect {
				names[i] = n.ID
			}
			note = "dolaylı etkilenen görevler değişmedi: " + strings.Join(names, ", ")
		}
	case "remove":
		err = r.Plan.Remove(args[0])
	case "role":
		err = r.Plan.SetRole(args[0], args[1])
	case "unref":
		err = r.Plan.RemoveReference(args[0], args[1])
	case "approve":
		_, err = r.Plan.Approve(args...)
	case "done":
		n, err := r.Plan.Task(args[0])
		if err != nil {
			return "", err
		}
		n.Status, n.Note, n.Feedback, n.Rejections = planner.Done, "elle bitmiş sayıldı", nil, 0
	}
	if err != nil {
		return "", err
	}
	return note, st.SavePlan(ctx, r)
}

// updatePlan, model çalışırken plan değişmiş olabileceği için değişikliği
// planın o anki haline uygular.
func updatePlan(ctx context.Context, st *store.Store, root, id string, fn func(*planner.Plan) error) (r *store.PlanRecord, err error) {
	for range 3 {
		if r, err = st.LoadPlan(ctx, root, id); err != nil {
			return nil, err
		}
		if err = idlePlan(r, false); err != nil {
			return nil, err
		}
		if err = fn(r.Plan); err != nil {
			return nil, err
		}
		if err = st.SavePlan(ctx, r); !errors.Is(err, store.ErrPlanChanged) {
			break
		}
	}
	return r, err
}

// chat, kullanıcının bir görev üzerine yazdığı mesajı yanıtlatır ve turu
// göreve kaydeder. Tur kaydedilemese de dönen cevap kaybolmaz.
func (j *job) chat(ctx context.Context, r *store.PlanRecord, node, message string) (t *planner.ChatTurn, err error) {
	if err := j.reader(ctx, func(o *agent.Options) { o.MCP = nil }, func(e *engine.Engine) (err error) {
		t, err = e.Talk(ctx, r.Plan, node, message)
		return err
	}); err != nil {
		return nil, fmt.Errorf("cevap alınamadı: %w", err)
	}
	if _, err = updatePlan(ctx, j.svc.store, j.root, r.ID, func(p *planner.Plan) error { return p.AddTurn(node, *t) }); err != nil {
		err = fmt.Errorf("cevap sohbete kaydedilemedi: %w", err)
	}
	return t, err
}

// refer, kullanıcının verdiği kaynağı okuyup özetletir ve göreve ekler.
func (j *job) refer(ctx context.Context, r *store.PlanRecord, node, input string) (*planner.Reference, error) {
	n, err := r.Plan.Task(node)
	if err != nil {
		return nil, err
	}
	src, err := reference.Load(ctx, j.root, input)
	if err != nil {
		return nil, err
	}
	j.step(node + ": kaynak okundu, özetleniyor")
	ref := planner.Reference{Kind: src.Kind, Source: src.Name}
	if err := j.reader(ctx, func(o *agent.Options) { o.MCP = nil }, func(e *engine.Engine) (err error) {
		ref.Digest, ref.Note, err = e.Digest(ctx, n, src.Name, src.Text)
		return err
	}); err != nil {
		return nil, fmt.Errorf("kaynak özetlenemedi: %w", err)
	}
	if src.Cut && ref.Note == "" {
		ref.Note = "kaynak uzun: yalnızca başı okundu"
	}
	_, err = updatePlan(ctx, j.svc.store, j.root, r.ID, func(p *planner.Plan) error { return p.AddReference(node, ref) })
	return &ref, err
}

func checkArgs(want map[string][2]int, op string, args []string) error {
	if n, ok := want[op]; !ok || len(args) < n[0] || len(args) > n[1] {
		return fmt.Errorf("geçersiz istek: %s", op)
	}
	return nil
}

var errNothingReady = errors.New("çalıştırılacak görev yok; önce onay bekleyen görevleri onayla")

// runnable, planın şimdi çalıştırılıp çalıştırılamayacağını denetler.
func runnable(ctx context.Context, r *store.PlanRecord) error {
	if err := idlePlan(r, true); err != nil {
		return err
	}
	if len(r.Plan.Ready()) == 0 {
		return errNothingReady
	}
	if slices.ContainsFunc(r.Plan.Leaves(), func(n *planner.Node) bool { return (n.Writes || n.Role == planner.DevOps) && n.Status != planner.Done }) {
		if _, err := gitpkg.New(ctx, r.Workspace, ""); err != nil {
			return fmt.Errorf("dosya değiştiren ya da test çalıştıran görevler ayrı bir kopyada çalışır; bunun için workspace bir git deposunda olmalı (git init): %w", err)
		}
	}
	return nil
}

// runPlan, runnable'dan geçmiş planı çalıştırır. Dönen sayı bitmeyen görevlerdir.
func (j *job) runPlan(ctx context.Context, r *store.PlanRecord) (unfinished int, err error) {
	o := j.options()
	o.NoSubAgents, o.Approver = false, j.approver
	sess, err := agent.Build(ctx, o)
	if err != nil {
		return 0, err
	}
	defer sess.Close()

	// Planı bu süreç adına sahiplen; aynı anda okuyan ikinci bir koşu burada düşer.
	r.OwnerPID = os.Getpid()
	r.OwnerStarted, _ = proc.StartTime(r.OwnerPID)
	if err := j.svc.store.SavePlan(ctx, r); err != nil {
		return 0, fmt.Errorf("plan başlatılamadı: %w", err)
	}
	_, err = sess.Engine.RunPlan(ctx, r.Plan, func(ctx context.Context) error { return j.svc.store.SavePlan(ctx, r) })
	r.OwnerPID, r.OwnerStarted = 0, ""
	if err := j.svc.store.SavePlan(context.WithoutCancel(ctx), r); err != nil {
		j.logger.Error("plan kaydedilemedi", "err", err)
	}
	return len(r.Plan.Leaves()) - doneTasks(r.Plan), err
}

func doneTasks(p *planner.Plan) (n int) {
	for _, l := range p.Leaves() {
		if l.Status == planner.Done {
			n++
		}
	}
	return n
}

const msgCombinedTest = "Görevler ayrı ayrı test edildi; birleşik hali test edilmedi. Projenin tüm testlerini bir kez çalıştır."

// talk, konseyde bir tur konuşturur: önce araştırmacı, sonra kontrolcü. Her
// konuşmacının bağlamı temizdir; MCP araçları kapalıdır, çünkü konsey yalnızca
// projeyi okur. Biri kullanılabilir bir cevap yazmazsa oturum değişmez.
func (j *job) talk(ctx context.Context, s *council.Session, user string) error {
	if err := s.CanTalk(); err != nil {
		return err
	}
	var p *council.Proposal
	var r *council.Review
	j.step(fmt.Sprintf("tur %d: araştırmacı konuşuyor", len(s.Rounds)+1))
	if err := j.reader(ctx, func(o *agent.Options) { o.MCP = nil }, func(e *engine.Engine) (err error) {
		p, err = e.CouncilPropose(ctx, s, user)
		return err
	}); err != nil {
		return fmt.Errorf("araştırmacı turu tamamlayamadı, hiçbir şey kaydedilmedi: %w", err)
	}
	j.step(fmt.Sprintf("tur %d: kontrolcü konuşuyor", len(s.Rounds)+1))
	if err := j.reader(ctx, func(o *agent.Options) {
		// Aynı turun ikinci oturumu: listede ayrıca görünmez.
		o.MCP, o.SessionID, o.ParentID = nil, newSessionID(), j.id
	}, func(e *engine.Engine) (err error) {
		r, err = e.CouncilReview(ctx, s, user, p)
		return err
	}); err != nil {
		return fmt.Errorf("kontrolcü turu tamamlayamadı, hiçbir şey kaydedilmedi: %w", err)
	}
	return s.AddRound(user, p, r)
}

// newCouncil, konseyi ilk turuyla açar.
func (j *job) newCouncil(ctx context.Context, topic string) (*store.CouncilRecord, error) {
	s := &council.Session{Topic: strings.TrimSpace(topic)}
	if err := j.talk(ctx, s, ""); err != nil {
		return nil, err
	}
	return j.svc.store.CreateCouncil(ctx, j.root, s)
}

// councilIntent, kullanıcının mesajını modele sormadan yorumlar: "k1
// onaylıyorum" → decide, "planı kilitle" → lock, diğerleri → say.
func councilIntent(s *council.Session, message string) (op string, ids []string, err error) {
	in := council.ParseIntent(message)
	open := s.Open()
	switch {
	case in.Kind == council.Lock:
		return "lock", nil, nil
	case in.Kind != council.Approve:
		return "say", nil, nil
	case len(in.IDs) > 0:
		return "decide", in.IDs, nil
	case len(open) == 0:
		return "", nil, errors.New("onay bekleyen karar yok")
	case in.All || len(open) == 1:
		return "decide", open, nil
	}
	return "", nil, fmt.Errorf("hangi kararı onaylıyorsun? Açık olanlar: %s (örnek: %s onaylıyorum)", strings.Join(open, ", "), open[0])
}

// councilArgs, karar defterini değiştiren işlemlerin argüman sayısıdır.
var councilArgs = map[string][2]int{"decide": {1, 99}, "amend": {2, 99}, "reject": {1, 99}}

// changeCouncil, kullanıcının kararını deftere yazar ve kaydeder.
func changeCouncil(ctx context.Context, st *store.Store, r *store.CouncilRecord, op string, args []string) error {
	err := checkArgs(councilArgs, op, args)
	if err != nil {
		return err
	}
	switch op {
	case "decide":
		err = r.Session.Decide(time.Now(), args...)
	case "amend":
		err = r.Session.Amend(time.Now(), args[0], strings.Join(args[1:], " "))
	case "reject":
		err = r.Session.Reject(args[0], strings.Join(args[1:], " "))
	}
	if err != nil {
		return err
	}
	return st.SaveCouncil(ctx, r)
}

// lock, onaylı kararlardan görev planı yazdırır ve konseyi kapatır. Plan
// onay bekler: görevler ancak kullanıcı onaylayıp çalıştırınca çalışır.
func (j *job) lock(ctx context.Context, r *store.CouncilRecord) (plan *store.PlanRecord, err error) {
	if err := r.Session.CanLock(); err != nil {
		return nil, err
	}
	j.step("onaylı kararlardan plan yazılıyor")
	err = j.reader(ctx, func(o *agent.Options) { o.MCP = nil }, func(e *engine.Engine) error {
		p, _, err := e.DraftPlan(ctx, r.Session.Request())
		if err != nil {
			return err
		}
		p.Request = r.Session.Topic
		if err := p.ApplyRules(r.Session.Rules()); err != nil {
			return err
		}
		plan, err = j.svc.store.LockCouncil(ctx, r, p)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("plan kilitlenmedi, konsey açık kaldı: %w", err)
	}
	return plan, nil
}

// --- daemon

var errNoDB = errors.New("planlar ve konsey veritabanında tutulur; daemon --db ile başlatılmalı")

// boardFunc, daemon'ın model gerektirmeyen plan ve konsey isteklerini yanıtlar.
func boardFunc(svc *services) func(context.Context, daemon.Message) (daemon.Message, error) {
	return func(ctx context.Context, req daemon.Message) (out daemon.Message, err error) {
		if svc.store == nil {
			return out, errNoDB
		}
		root, err := filepath.Abs(req.Workspace)
		if err != nil {
			return out, err
		}
		redactAll(svc, req.Args)
		kind, op, _ := strings.Cut(req.Op, "_")
		switch {
		case req.Op == daemon.OpList:
			return boardList(ctx, svc.store, root)
		case req.RecordID == "":
			return out, errors.New("record_id is required")
		case kind == "plan":
			r, err := svc.store.LoadPlan(ctx, root, req.RecordID)
			if err != nil {
				return out, err
			}
			if op != "show" {
				if out.Warning, err = changePlan(ctx, svc.store, r, op, req.Deep, req.Args); err != nil {
					return daemon.Message{}, err
				}
			}
			out.Plans = []daemon.PlanInfo{planInfo(r, true)}
			return out, nil
		case kind == "council":
			r, err := svc.store.LoadCouncil(ctx, root, req.RecordID)
			if err != nil {
				return out, err
			}
			if op != "show" {
				if err := changeCouncil(ctx, svc.store, r, op, req.Args); err != nil {
					return out, err
				}
			}
			out.Councils = []daemon.CouncilInfo{councilInfo(r, true)}
			return out, nil
		}
		return out, checkArgs(nil, req.Op, nil)
	}
}

// maxBoard, listede gösterilen en fazla plan ve konsey sayısıdır.
const maxBoard = 30

func boardList(ctx context.Context, st *store.Store, root string) (out daemon.Message, err error) {
	plans, err := st.ListPlans(ctx, root)
	if err != nil {
		return out, err
	}
	councils, err := st.ListCouncils(ctx, root)
	if err != nil {
		return out, err
	}
	for _, r := range plans[:min(len(plans), maxBoard)] {
		out.Plans = append(out.Plans, planInfo(r, false))
	}
	for _, r := range councils[:min(len(councils), maxBoard)] {
		out.Councils = append(out.Councils, councilInfo(r, false))
	}
	return out, nil
}

func planInfo(r *store.PlanRecord, detail bool) daemon.PlanInfo {
	info := daemon.PlanInfo{ID: r.ID, Title: boardTitle(r.Plan.Request), CreatedAt: r.CreatedAt, Running: planRunning(r),
		Done: doneTasks(r.Plan), Total: len(r.Plan.Leaves())}
	if detail {
		info.Plan, info.Waiting = r.Plan, map[string][]string{}
		for _, n := range r.Plan.Leaves() {
			if w := r.Plan.Waiting(n); len(w) > 0 {
				info.Waiting[n.ID] = w
			}
		}
	}
	return info
}

func councilInfo(r *store.CouncilRecord, detail bool) daemon.CouncilInfo {
	s := r.Session
	info := daemon.CouncilInfo{ID: r.ID, Title: boardTitle(s.Topic), CreatedAt: r.CreatedAt, Rounds: len(s.Rounds), MaxRounds: council.MaxRounds,
		Open: len(s.Open()), PlanID: s.PlanID}
	if detail {
		info.Session = s
	}
	return info
}

func boardTitle(s string) string {
	r := []rune(oneLine(s))
	if len(r) > 200 {
		return string(r[:200]) + " …"
	}
	return string(r)
}

// redactAll, kullanıcının yazdıklarındaki sırları maskeler: bunlar da
// veritabanına ve modele gider.
func redactAll(svc *services, texts []string) {
	secrets := agent.NewRedactor(svc.apiKey, svc.strong)
	for i := range texts {
		texts[i], _ = secrets.Redact(texts[i])
	}
}

// boardRunner, modelle çalışan bir plan ya da konsey işlemini daemon oturumu
// olarak yürütür.
type boardRunner struct {
	run    func(ctx context.Context, b *boardRunner) (*engine.Result, error)
	record string // işlemin oluşturduğu ya da değiştirdiği kayıt
	op     string // o kaydı açan işlem
}

func (b *boardRunner) Run(ctx context.Context, _ string) (*engine.Result, error) {
	return b.run(ctx, b)
}

// Record, daemon'ın son mesaja eklediği kayıttır.
func (b *boardRunner) Record() (op, id string) { return b.op, b.record }

// board, req.Op'u çalıştıracak oturumu kurar. İstek şimdiden yanlışsa hata
// döner ve oturum hiç başlamaz.
func (j *job) board(ctx context.Context, req daemon.Message) (*boardRunner, error) {
	if j.svc.store == nil {
		return nil, errNoDB
	}
	if info, err := os.Stat(j.root); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("workspace bir dizin değil: %s", j.root)
	}
	text := []string{req.Prompt}
	redactAll(j.svc, text)
	j.step = func(t string) { j.terminal("", t) }
	made := func(op, id, answer string) func(*boardRunner) (*engine.Result, error) {
		return func(b *boardRunner) (*engine.Result, error) {
			b.op, b.record = op, id
			return &engine.Result{Answer: answer}, nil
		}
	}

	switch req.Op {
	case daemon.OpPlanNew:
		return &boardRunner{run: func(ctx context.Context, b *boardRunner) (*engine.Result, error) {
			r, err := j.newPlan(ctx, text[0])
			if err != nil {
				return nil, err
			}
			return made(daemon.OpPlanShow, r.ID, "Plan hazır. Hiçbir şey çalıştırılmadı; görevleri inceleyip onayla.")(b)
		}}, nil
	case daemon.OpCouncilNew:
		return &boardRunner{run: func(ctx context.Context, b *boardRunner) (*engine.Result, error) {
			r, err := j.newCouncil(ctx, text[0])
			if err != nil {
				return nil, err
			}
			return made(daemon.OpCouncilShow, r.ID, "İlk tur bitti. Önerilen kararlara bak.")(b)
		}}, nil
	case daemon.OpPlanRun:
		r, err := j.svc.store.LoadPlan(ctx, j.root, req.RecordID)
		if err == nil {
			err = runnable(ctx, r)
		}
		if err != nil {
			return nil, err
		}
		return &boardRunner{op: daemon.OpPlanShow, record: r.ID, run: func(ctx context.Context, _ *boardRunner) (*engine.Result, error) {
			unfinished, err := j.runPlan(ctx, r)
			if err != nil {
				return nil, err
			}
			res := &engine.Result{Answer: fmt.Sprintf("%d/%d görev bitti.", doneTasks(r.Plan), len(r.Plan.Leaves()))}
			if unfinished > 0 {
				res.Warning = fmt.Sprintf("%d görev bitmedi; nedeni görevin kartında yazıyor.", unfinished)
			} else if r.Plan.NeedsCombinedTest() {
				res.Warning = msgCombinedTest
			}
			return res, nil
		}}, nil
	}

	if req.Op == daemon.OpPlanChat || req.Op == daemon.OpPlanRef {
		return j.taskRunner(ctx, req.Op, req.RecordID, req.Args[0], text[0])
	}

	r, err := j.svc.store.LoadCouncil(ctx, j.root, req.RecordID)
	if err != nil {
		return nil, err
	}
	op, ids := "lock", []string(nil)
	if req.Op == daemon.OpCouncilSay {
		if op, ids, err = councilIntent(r.Session, text[0]); err != nil {
			return nil, err
		}
	}
	switch op {
	case "lock":
		err = r.Session.CanLock()
	case "say":
		err = r.Session.CanTalk()
	}
	if err != nil {
		return nil, err
	}
	return &boardRunner{op: daemon.OpCouncilShow, record: r.ID, run: func(ctx context.Context, b *boardRunner) (*engine.Result, error) {
		switch op {
		case "lock":
			p, err := j.lock(ctx, r)
			if err != nil {
				return nil, err
			}
			return made(daemon.OpPlanShow, p.ID, "Konsey kilitlendi ve plan yazıldı. Hiçbir görev çalıştırılmadı.")(b)
		case "decide":
			if err := changeCouncil(ctx, j.svc.store, r, op, ids); err != nil {
				return nil, err
			}
			return &engine.Result{Answer: "Onaylandı: " + strings.Join(ids, ", ")}, nil
		}
		if err := j.talk(ctx, r.Session, text[0]); err != nil {
			return nil, err
		}
		return &engine.Result{Answer: fmt.Sprintf("Tur %d bitti.", len(r.Session.Rounds))}, j.svc.store.SaveCouncil(ctx, r)
	}}, nil
}

// taskRunner, tek bir görev üzerindeki sohbeti ya da kaynak eklemeyi yürütür.
func (j *job) taskRunner(ctx context.Context, op, plan, node, text string) (*boardRunner, error) {
	r, err := j.svc.store.LoadPlan(ctx, j.root, plan)
	if err == nil {
		err = idlePlan(r, false)
	}
	if err == nil {
		_, err = r.Plan.Task(node)
	}
	if err == nil && op == daemon.OpPlanRef {
		err = r.Plan.CanRefer(node)
	}
	if err != nil {
		return nil, err
	}
	return &boardRunner{op: daemon.OpPlanShow, record: r.ID, run: func(ctx context.Context, _ *boardRunner) (*engine.Result, error) {
		if op == daemon.OpPlanRef {
			if _, err := j.refer(ctx, r, node, text); err != nil {
				return nil, err
			}
			return &engine.Result{Answer: node + " görevine kaynak eklendi. Özetini kontrol edip görevi yeniden onayla."}, nil
		}
		t, err := j.chat(ctx, r, node, text)
		if t == nil {
			return nil, err
		}
		res := &engine.Result{Answer: t.Reply}
		if err != nil {
			res.Warning = err.Error()
		}
		return res, nil
	}}, nil
}
