package main

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/syhgorath/agatha/internal/daemon"
	"github.com/syhgorath/agatha/internal/planner"
	"github.com/syhgorath/agatha/internal/security"
	"github.com/syhgorath/agatha/internal/store"
)

// deskDaemon, planları ve konseyi veritabanında tutan gerçek daemon'dır.
type deskDaemon struct {
	t              *testing.T
	socket, ws, db string
}

func startDesk(t *testing.T, model string) *deskDaemon {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	dir, err := os.MkdirTemp("/tmp", "agd") // Unix soket yolu kısa olmalı
	if err != nil {
		t.Fatal(err)
	}
	d := &deskDaemon{t: t, socket: filepath.Join(dir, "s"), ws: t.TempDir(), db: filepath.Join(dir, "a.db")}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan int, 1)
	var stderr syncBuffer
	go func() {
		served <- run(ctx, []string{"serve", "--socket", d.socket, "--ollama-url", model, "--audit-log", "", "--db", d.db},
			runEnv{stdin: strings.NewReader(""), stdout: io.Discard, stderr: &stderr})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-served:
		case <-time.After(10 * time.Second):
			t.Error("serve did not stop")
		}
		os.RemoveAll(dir)
	})
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(d.socket); err == nil {
			return d
		}
		if time.Now().After(deadline) {
			t.Fatalf("daemon did not start:\n%s", stderr.String())
		}
	}
}

// board, tek seferlik bir plan ya da konsey isteği gönderir.
func (d *deskDaemon) board(op, id string, args ...string) daemon.Message {
	d.t.Helper()
	m, err := daemon.Request(d.socket, daemon.Message{Type: daemon.TypeBoard, Workspace: d.ws, Op: op, RecordID: id, Args: args})
	if err != nil {
		d.t.Fatal(err)
	}
	return m
}

func (d *deskDaemon) plan(op, id string, args ...string) *planner.Plan {
	d.t.Helper()
	m := d.board(op, id, args...)
	if len(m.Plans) != 1 || m.Plans[0].Plan == nil {
		d.t.Fatalf("%s %v = %+v", op, args, m)
	}
	return m.Plans[0].Plan
}

func (d *deskDaemon) refused(m daemon.Message, want string) {
	d.t.Helper()
	if m.Type != daemon.TypeError || !strings.Contains(m.Error, want) {
		d.t.Errorf("got %+v, want an error with %q", m, want)
	}
}

// session, işlemi oturum olarak başlatır. İlk mesaj started ya da error'dır.
func (d *deskDaemon) session(op, id, prompt string) (*daemon.Client, daemon.Message) {
	d.t.Helper()
	c, err := daemon.Dial(d.socket)
	if err != nil {
		d.t.Fatal(err)
	}
	d.t.Cleanup(func() { c.Close() })
	c.Send(daemon.Message{Type: daemon.TypeStart, Workspace: d.ws, Op: op, RecordID: id, Prompt: prompt, Replay: true})
	return c, d.recv(c)
}

func (d *deskDaemon) recv(c *daemon.Client) daemon.Message {
	d.t.Helper()
	m, err := c.Recv()
	if err != nil {
		d.t.Fatal(err)
	}
	return m
}

// final, oturumu sonuna kadar izler.
func (d *deskDaemon) final(op, id, prompt string) daemon.Message {
	d.t.Helper()
	c, m := d.session(op, id, prompt)
	for m.Type != daemon.TypeResult && m.Type != daemon.TypeError {
		m = d.recv(c)
	}
	return m
}

func statuses(p *planner.Plan) string {
	var out []string
	for _, n := range p.Leaves() {
		out = append(out, string(n.Status))
	}
	return strings.Join(out, " ")
}

const fakeSecret = "sk-ant-api03-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

func TestPlanOnTheDaemon(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	d := startDesk(t, planServer(t))
	for _, n := range []string{"a", "b", "c"} {
		os.WriteFile(filepath.Join(d.ws, n+".txt"), []byte("eski\n"), 0o644)
	}
	if m := d.board(daemon.OpList, ""); m.Type != daemon.TypeBoard || len(m.Plans)+len(m.Councils) != 0 {
		t.Fatalf("empty list = %+v", m)
	}

	res := d.final(daemon.OpPlanNew, "", "dosyaları düzelt")
	id := res.RecordID
	if res.Type != daemon.TypeResult || res.Op != daemon.OpPlanShow || id == "" {
		t.Fatalf("new = %+v", res)
	}
	list := d.board(daemon.OpList, "").Plans
	if len(list) != 1 || list[0].ID != id || list[0].Title != "dosyaları düzelt" || list[0].Total != 3 || list[0].Done != 0 || list[0].Plan != nil {
		t.Fatalf("list = %+v", list)
	}
	show := d.board(daemon.OpPlanShow, id).Plans[0]
	if statuses(show.Plan) != "DRAFT DRAFT DRAFT" || strings.Join(show.Waiting["t3"], " ") != "t1" || len(show.Waiting) != 1 {
		t.Fatalf("show = %+v", show)
	}

	// Kullanıcının yazdığı sır veritabanına girmez.
	if p := d.plan("plan_edit", id, "t2", "DOSYA b.txt "+fakeSecret); strings.Contains(p.Node("t2").Description, "AAAA") {
		t.Errorf("the secret was stored: %s", p.Node("t2").Description)
	}
	d.plan("plan_edit", id, "t2", "DOSYA b.txt")
	if p := d.plan("plan_role", id, "t2", "frontend"); p.Node("t2").Role != planner.Frontend {
		t.Errorf("role = %s", p.Node("t2").Role)
	}
	d.refused(d.board("plan_remove", id, "t1"), "t3")
	d.refused(d.board("plan_edit", id, "t1"), "edit")
	d.refused(d.board("plan_done", id), "done")
	d.refused(d.board("plan_run", id), "run")
	d.refused(d.board("plan_approve", "yok"), "yok planı yok")
	d.refused(d.board("plan_approve", "", "t1"), "record_id")
	d.refused(d.board("bozuk", id), "bozuk")

	// Onaylanmamış ve git deposunda olmayan plan oturum bile açmaz.
	_, m := d.session(daemon.OpPlanRun, id, "")
	d.refused(m, "onay bekleyen")
	if p := d.plan("plan_approve", id); statuses(p) != "LOCKED LOCKED LOCKED" {
		t.Fatalf("approve: %s", statuses(p))
	}
	_, m = d.session(daemon.OpPlanRun, id, "")
	d.refused(m, "git init")
	if out, err := exec.Command("git", "-C", d.ws, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}

	c, m := d.session(daemon.OpPlanRun, id, "")
	if m.Type != daemon.TypeStarted {
		t.Fatalf("run = %+v", m)
	}
	var building, approvals int
	started := false
	for m.Type != daemon.TypeResult {
		switch m = d.recv(c); m.Type {
		case daemon.TypeStarted: // Replay: sayfa yenilense de hangi planın çalıştığı bilinir
			started = m.Op == daemon.OpPlanRun && m.RecordID == id && m.Workspace == d.ws
		case daemon.TypeEvent:
			if p, _ := m.Event.Payload.(map[string]any); m.Event.Kind == "NodeStatusChanged" && p["to"] == "BUILDING" {
				building++
			}
		case daemon.TypeApprovalRequest:
			if approvals++; approvals == 1 {
				if info := d.board(daemon.OpPlanShow, id).Plans[0]; !info.Running || !strings.Contains(statuses(info.Plan), "BUILDING") {
					t.Errorf("while running = %+v %s", info, statuses(info.Plan))
				}
				d.refused(d.board("plan_edit", id, "t2", "DOSYA c.txt"), "çalışıyor")
				_, again := d.session(daemon.OpPlanRun, id, "")
				d.refused(again, "çalışıyor")
			}
			c.Send(daemon.Message{Type: daemon.TypeApprove, ApprovalID: m.ApprovalID, Responses: []security.Response{{Verdict: security.VerdictApprove}}})
		case daemon.TypeError:
			t.Fatalf("run failed: %+v", m)
		}
	}
	if !started || building != 3 || approvals != 3 || m.RecordID != id || !strings.Contains(m.Answer, "3/3") || m.Warning != msgCombinedTest {
		t.Fatalf("started=%v building=%d approvals=%d %+v", started, building, approvals, m)
	}
	for _, n := range []string{"a", "b", "c"} {
		if b, _ := os.ReadFile(filepath.Join(d.ws, n+".txt")); string(b) != "yeni\n" {
			t.Errorf("%s.txt = %q", n, b)
		}
	}
	info := d.board(daemon.OpPlanShow, id).Plans[0]
	if info.Running || info.Done != 3 {
		t.Errorf("after the run = %+v", info)
	}
}

// Reddedilen değişiklik sonuçta "bitmedi" diye görünür ve iptal edilen plan
// yeniden çalıştırılabilir halde kalır.
func TestPlanOnTheDaemonUnfinishedAndCancelled(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	d := startDesk(t, planServer(t))
	for _, n := range []string{"a", "b", "c"} {
		os.WriteFile(filepath.Join(d.ws, n+".txt"), []byte("eski\n"), 0o644)
	}
	if out, err := exec.Command("git", "-C", d.ws, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	id := d.final(daemon.OpPlanNew, "", "dosyaları düzelt").RecordID
	d.plan("plan_approve", id)

	c, m := d.session(daemon.OpPlanRun, id, "")
	run := m.SessionID
	for approvals := 0; approvals < 2; m = d.recv(c) {
		if m.Type == daemon.TypeApprovalRequest {
			if approvals++; approvals == 1 { // ilk görev uygulanır, ikincisinde iptal
				c.Send(daemon.Message{Type: daemon.TypeApprove, ApprovalID: m.ApprovalID, Responses: []security.Response{{Verdict: security.VerdictApprove}}})
			}
		}
	}
	c.Send(daemon.Message{Type: daemon.TypeCancel})
	for m.Type != daemon.TypeError {
		m = d.recv(c)
	}
	// Plan koşusu sohbet olarak sürdürülemez; planı yeniden çalıştırmak sürdürür.
	if r, err := daemon.Request(d.socket, daemon.Message{Type: daemon.TypeResume, SessionID: run}); err != nil || r.Type != daemon.TypeError {
		t.Errorf("a plan run was resumed as a chat: %+v %v", r, err)
	}
	if m.RecordID != id || m.Op != daemon.OpPlanShow {
		t.Errorf("a cancelled run must still point to its plan: %+v", m)
	}
	info := d.board(daemon.OpPlanShow, id).Plans[0]
	if info.Running || strings.Contains(statuses(info.Plan), "BUILDING") {
		t.Fatalf("after cancel = %+v %s", info, statuses(info.Plan))
	}

	c, m = d.session(daemon.OpPlanRun, id, "")
	for m.Type != daemon.TypeResult {
		if m = d.recv(c); m.Type == daemon.TypeApprovalRequest {
			c.Send(daemon.Message{Type: daemon.TypeApprove, ApprovalID: m.ApprovalID, Responses: []security.Response{{Verdict: security.VerdictDeny}}})
		} else if m.Type == daemon.TypeError {
			t.Fatalf("run failed: %+v", m)
		}
	}
	if !strings.Contains(m.Answer, "1/3") || !strings.Contains(m.Warning, "2 görev bitmedi") {
		t.Fatalf("result = %+v", m)
	}
	changed := 0
	for _, n := range []string{"a", "b", "c"} {
		if b, _ := os.ReadFile(filepath.Join(d.ws, n+".txt")); string(b) != "eski\n" {
			changed++
		}
	}
	if changed != 1 {
		t.Errorf("%d files changed, only one change was approved", changed)
	}
}

func TestCouncilOnTheDaemon(t *testing.T) {
	srv := &councilServer{reply: map[string][]string{
		"researcher": {
			`{"points":["p"],"decisions":[{"id":"k1","topic":"Depo","decision":"SQLite kullan","reason":"tek dosya"},{"id":"k2","topic":"Dil","decision":"Go kullan","reason":"r"}]}`,
			`{"points":["Uygun"]}`,
		},
		"reviewer": {goodReview},
		"planning": {`{"goal":"notları sakla","tasks":[{"id":"t1","module":"a","title":"depo","description":"k1 kararına göre yaz","depends_on":[],"changes_code":true}]}`},
	}}
	d := startDesk(t, srv.start(t))
	res := d.final(daemon.OpCouncilNew, "", "notları sakla "+fakeSecret)
	id := res.RecordID
	if res.Type != daemon.TypeResult || res.Op != daemon.OpCouncilShow || id == "" {
		t.Fatalf("new = %+v", res)
	}
	show := d.board(daemon.OpCouncilShow, id).Councils[0]
	if show.Session == nil || strings.Contains(show.Session.Topic, "AAAA") || show.Rounds != 1 || show.Open != 2 || show.MaxRounds != 6 {
		t.Fatalf("show = %+v", show)
	}

	// Eksik ya da belirsiz istek oturum açmaz.
	_, m := d.session(daemon.OpCouncilLock, id, "")
	d.refused(m, "k1, k2")
	_, m = d.session(daemon.OpCouncilSay, id, "tamam")
	d.refused(m, "hangi kararı")
	_, m = d.session(daemon.OpCouncilSay, id, "")
	d.refused(m, "required")
	d.refused(d.board("council_decide", id), "decide")
	d.refused(d.board("council_decide", id, "k9"), "k9")

	if s := d.board("council_amend", id, "k1", "PostgreSQL kullan").Councils[0].Session; s.Decision("k1").Text != "PostgreSQL kullan" || s.Decision("k1").Status != "DECIDED" {
		t.Errorf("amend = %+v", s.Decision("k1"))
	}
	if s := d.board("council_reject", id, "k2", "gerek yok").Councils[0].Session; s.Decision("k2").Status != "REJECTED" || s.Decision("k2").Note != "gerek yok" {
		t.Errorf("reject = %+v", s.Decision("k2"))
	}
	calls := len(srv.msgs)
	if res = d.final(daemon.OpCouncilSay, id, "k2 onaylıyorum"); res.Answer != "Onaylandı: k2" || len(srv.msgs) != calls {
		t.Errorf("decide = %+v, %d model calls", res, len(srv.msgs)-calls)
	}
	if res = d.final(daemon.OpCouncilSay, id, "Ne eksik?"); !strings.Contains(res.Answer, "Tur 2") || res.RecordID != id {
		t.Errorf("say = %+v", res)
	}
	if show = d.board(daemon.OpCouncilShow, id).Councils[0]; show.Rounds != 2 || show.Session.Rounds[1].User != "Ne eksik?" {
		t.Errorf("after say = %+v", show)
	}

	// Her tur, iki konuşmacısı olsa da listede tek oturumdur.
	st, err := store.Open(context.Background(), d.db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if rows, _ := st.ListSessions(context.Background(), 0); len(rows) != 2 {
		t.Errorf("%d sessions for 2 rounds", len(rows))
	}

	res = d.final(daemon.OpCouncilLock, id, "")
	if res.Op != daemon.OpPlanShow || res.RecordID == "" {
		t.Fatalf("lock = %+v", res)
	}
	if p := d.plan(daemon.OpPlanShow, res.RecordID); !strings.Contains(p.Node("t1").Description, "PostgreSQL kullan") || statuses(p) != "DRAFT" {
		t.Errorf("plan = %s", p.Node("t1").Description)
	}
	if list := d.board(daemon.OpList, "").Councils; len(list) != 1 || list[0].PlanID != res.RecordID || list[0].Session != nil {
		t.Errorf("list = %+v", list)
	}
	_, m = d.session(daemon.OpCouncilSay, id, "bir şey daha")
	d.refused(m, "kilitlendi")
}

// Tur tamamlanamazsa konsey değişmez; istemci yine de hangi konsey olduğunu bilir.
func TestCouncilRoundFailsOnTheDaemon(t *testing.T) {
	srv := &councilServer{reply: map[string][]string{
		"researcher": {`{"decisions":[{"id":"k1","topic":"Depo","decision":"SQLite","reason":"r"}]}`},
		"reviewer":   {goodReview, `{"risks":[]}`},
	}}
	d := startDesk(t, srv.start(t))
	id := d.final(daemon.OpCouncilNew, "", "x").RecordID
	res := d.final(daemon.OpCouncilSay, id, "devam")
	if res.Type != daemon.TypeError || res.Code != daemon.ErrCodeFailed || res.RecordID != id || !strings.Contains(res.Error, "kontrolcü") {
		t.Errorf("failed round = %+v", res)
	}
	if show := d.board(daemon.OpCouncilShow, id).Councils[0]; show.Rounds != 1 {
		t.Errorf("rounds = %d", show.Rounds)
	}
	if m := d.final(daemon.OpCouncilNew, "", "y"); m.Type != daemon.TypeError || m.RecordID != "" {
		t.Errorf("failed new = %+v", m)
	}
}
