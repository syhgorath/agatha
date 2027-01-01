package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/syhgorath/agatha/internal/daemon"
	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/planner"
	"github.com/syhgorath/agatha/internal/proc"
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
func (d *deskDaemon) session(op, id, prompt string, args ...string) (*daemon.Client, daemon.Message) {
	d.t.Helper()
	c, err := daemon.Dial(d.socket)
	if err != nil {
		d.t.Fatal(err)
	}
	d.t.Cleanup(func() { c.Close() })
	c.Send(daemon.Message{Type: daemon.TypeStart, Workspace: d.ws, Op: op, RecordID: id, Prompt: prompt, Args: args, Replay: true})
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
func (d *deskDaemon) final(op, id, prompt string, args ...string) daemon.Message {
	d.t.Helper()
	c, m := d.session(op, id, prompt, args...)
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
				_, again = d.session(daemon.OpPlanChat, id, "soru", "t2")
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
	// İkinci onay istenince yeni mesaj beklenmez: cevap verilene kadar hiç gelmeyebilir.
	for approvals := 0; approvals < 2; {
		if m = d.recv(c); m.Type == daemon.TypeApprovalRequest {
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

// taskServer, plan yazan, görev üzerine konuşan ve kaynak özetleyen sahte
// modeldir. during, sohbet cevabı yazılırken çağrılır.
func taskServer(t *testing.T, during func()) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		var req struct{ Messages []llm.Message }
		json.NewDecoder(r.Body).Decode(&req)
		out := `{"goal":"h","tasks":[{"id":"t1","module":"m","title":"a","description":"a yaz","role":"backend"},{"id":"t2","module":"m","title":"b","description":"b yaz","role":"backend"}]}`
		switch system := req.Messages[0].Content; {
		case strings.Contains(system, "wants to talk about one of them"):
			during()
			out = `{"reply":"Boş metni reddetmeli.","new_description":"a yaz, boş metni reddet"}`
		case strings.Contains(system, "summarize reference material"):
			out = `{"digest":["KAYNAK ÖZETİ"]}`
		}
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": llm.Message{Role: llm.RoleAssistant, Content: out}}}})
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestTaskChatAndReferencesOnTheDaemon(t *testing.T) {
	during := func() {}
	d := startDesk(t, taskServer(t, func() { during() }))
	id := d.final(daemon.OpPlanNew, "", "x").RecordID
	d.plan("plan_approve", id)

	// Cevap yazılırken kullanıcı başka bir görevi değiştirir: ikisi de kalır.
	during = func() { d.plan("plan_edit", id, "t2", "b değişti") }
	res := d.final(daemon.OpPlanChat, id, "Boş gelirse? "+fakeSecret, "t1")
	if res.Type != daemon.TypeResult || res.Answer != "Boş metni reddetmeli." || res.Warning != "" || res.RecordID != id || res.Op != daemon.OpPlanShow {
		t.Fatalf("chat = %+v", res)
	}
	p := d.plan(daemon.OpPlanShow, id)
	n := p.Node("t1")
	if len(n.Chat) != 1 || strings.Contains(n.Chat[0].User, "AAAA") || n.Description != "a yaz" || n.Status != planner.Locked || p.Node("t2").Description != "b değişti" || len(p.Node("t2").Chat) != 0 {
		t.Fatalf("after chat = %+v, t2 %+v", n, p.Node("t2"))
	}
	d.refused(d.board("plan_accept", id, "t2"), "öneri yok")
	if n = d.plan("plan_accept", id, "t1").Node("t1"); n.Description != "a yaz, boş metni reddet" || n.Status != planner.Draft {
		t.Errorf("accept = %+v", n)
	}

	os.WriteFile(filepath.Join(d.ws, "sema.sql"), []byte(strings.Repeat("create table notlar;\n", 500)), 0o644)
	d.plan("plan_approve", id)
	if res = d.final(daemon.OpPlanRef, id, "sema.sql", "t1"); res.Type != daemon.TypeResult || res.RecordID != id {
		t.Fatalf("ref = %+v", res)
	}
	n = d.plan(daemon.OpPlanShow, id).Node("t1")
	if len(n.References) != 1 || n.References[0].Source != "sema.sql" || n.References[0].Digest[0] != "KAYNAK ÖZETİ" || n.Status != planner.Draft {
		t.Fatalf("after ref = %+v", n)
	}
	if res = d.final(daemon.OpPlanRef, id, "yok.sql", "t1"); res.Type != daemon.TypeError || res.RecordID != id || !strings.Contains(res.Error, "yok.sql") {
		t.Errorf("missing file = %+v", res)
	}
	d.final(daemon.OpPlanRef, id, "kısa bir not", "t1")
	d.final(daemon.OpPlanRef, id, "ikinci kısa not", "t1")
	_, m := d.session(daemon.OpPlanRef, id, "bir not daha", "t1")
	d.refused(m, "en fazla 3")
	if n = d.plan("plan_unref", id, "t1", "r1").Node("t1"); len(n.References) != 2 || n.References[0].Digest[0] != "kısa bir not" {
		t.Errorf("unref = %+v", n.References)
	}
	for _, op := range []string{daemon.OpPlanChat, daemon.OpPlanRef} {
		_, m = d.session(op, id, "x", "m1")
		d.refused(m, "m1")
	}

	// Oturuma sonradan bağlanan sayfa hangi görev olduğunu bilir.
	c, m := d.session(daemon.OpPlanChat, id, "soru", "t2")
	for m.Type == daemon.TypeStarted && len(m.Args) == 0 {
		m = d.recv(c)
	}
	if m.Type != daemon.TypeStarted || m.Args[0] != "t2" {
		t.Errorf("replayed start = %+v", m)
	}
	for m.Type != daemon.TypeResult {
		m = d.recv(c)
	}

	// Bu sırada plan çalışmaya başlarsa cevap kaybolmaz ama kaydedilemez.
	st, err := store.Open(context.Background(), d.db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	during = func() {
		r, err := st.LoadPlan(context.Background(), d.ws, id)
		if err != nil {
			t.Error(err)
			return
		}
		r.OwnerPID = os.Getpid()
		r.OwnerStarted, _ = proc.StartTime(r.OwnerPID)
		if err := st.SavePlan(context.Background(), r); err != nil {
			t.Error(err)
		}
	}
	if res = d.final(daemon.OpPlanChat, id, "bir soru daha", "t2"); res.Answer == "" || !strings.Contains(res.Warning, "kaydedilemedi") {
		t.Errorf("chat while the plan starts = %+v", res)
	}
	if n = d.plan(daemon.OpPlanShow, id).Node("t2"); len(n.Chat) != 1 {
		t.Errorf("%d turns", len(n.Chat))
	}
}

func TestTaskChatAndReferencesInTheTerminal(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ws, dir := t.TempDir(), t.TempDir()
	url := taskServer(t, func() {})
	plan := func(want int, args ...string) (string, string) {
		t.Helper()
		e, out, errOut := env("", false)
		base := []string{"plan", "--ollama-url", url, "--workspace", ws, "--db", filepath.Join(dir, "a.db"), "--audit-log", "", "--log-dir", dir}
		if code := run(context.Background(), append(base, args...), e); code != want {
			t.Fatalf("plan %v: exit %d, want %d\n%s\n%s", args, code, want, out, errOut)
		}
		return out.String(), errOut.String()
	}
	plan(0, "new", "x")
	if out, errOut := plan(0, "chat", "t1", "boş", "gelirse?"); !strings.Contains(out, "Boş metni reddetmeli.\n\nÖnerilen görev metni:\na yaz, boş metni reddet") || !strings.Contains(errOut, "plan accept t1") {
		t.Errorf("chat:\n%s\n%s", out, errOut)
	}
	if out, _ := plan(0, "accept", "t1"); !strings.Contains(out, "a yaz, boş metni reddet") {
		t.Errorf("accept:\n%s", out)
	}
	if out, _ := plan(0, "ref", "t1", "kısa", "not", fakeSecret); !strings.Contains(out, "· kısa not") || strings.Contains(out, "AAAA") {
		t.Errorf("ref:\n%s", out)
	}
	if out, _ := plan(0, "unref", "t1", "r1"); strings.Contains(out, "kısa not") {
		t.Errorf("unref:\n%s", out)
	}
	plan(1, "chat", "t9", "x")
	plan(1, "ref", "t1", "http://127.0.0.1:1/")
	plan(2, "chat", "t1")
	if got := visibleLines("a\x1b[2J\nb"); got != `a\x1b[2J`+"\nb" {
		t.Errorf("visibleLines = %q", got)
	}
}

// Plan, okunmasıyla kaydedilmesi arasında değişirse değişiklik yeni hale
// uygulanır; sürekli değişiyorsa hata döner.
func TestUpdatePlanRetriesOnTheNewState(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	p, err := planner.Parse("x", `{"goal":"h","tasks":[{"id":"t1","title":"a","description":"b","role":"backend"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := st.CreatePlan(ctx, "/ws", p)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ conflicts, calls int }{{1, 2}, {99, 3}} {
		calls := 0
		r, err := updatePlan(ctx, st, "/ws", rec.ID, func(p *planner.Plan) error {
			if calls++; calls <= c.conflicts {
				other, err := st.LoadPlan(ctx, "/ws", rec.ID)
				if err != nil {
					return err
				}
				other.Plan.Edit("root", "başkası yazdı", false)
				if err := st.SavePlan(ctx, other); err != nil {
					return err
				}
			}
			return p.AddTurn("t1", planner.ChatTurn{User: "s", Reply: "r"})
		})
		if calls != c.calls || (err != nil) != (c.conflicts == 99) {
			t.Fatalf("%d conflicts: %d calls, %v", c.conflicts, calls, err)
		}
		if err == nil && (r.Plan.Node("root").Description != "başkası yazdı" || len(r.Plan.Node("t1").Chat) != 1) {
			t.Errorf("plan = %+v", r.Plan)
		}
	}
}
