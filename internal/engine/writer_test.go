package engine

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	gitpkg "github.com/syhgorath/agatha/internal/git"
	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/security"
	"github.com/syhgorath/agatha/internal/tools"
	"github.com/syhgorath/agatha/internal/tools/shell"
)

const (
	writeTask = `{"task":"a.txt'yi değiştir","profile":"workspace-write"}`
	editA     = `{"path":"a.txt","old_text":"eski","new_text":"yeni"}`
)

// writeSession, gerçek bir git deposunda, gerçek araçlarla kurulu bir oturumdur.
type writeSession struct {
	*Engine
	dir     string
	p       *scriptedProvider
	offered []bool
}

func newWriteSession(t *testing.T, ap security.Approver, cfg Config, replies ...llm.Message) *writeSession {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("eski\n"), 0o644)
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "ilk"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	cfg.SessionID, cfg.Approver = "ana", ap
	g, err := gitpkg.New(context.Background(), dir, cfg.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Checkpointer = g
	p := &scriptedProvider{replies: replies}
	reg := tools.NewWorkspaceRegistry(dir)
	e := New(p, reg, nil, cfg)
	spawn := NewSpawnTool(e, tools.NewReadOnlyRegistry(dir))
	spawn.Write = &WriteSupport{Git: g, Tools: func(root string) (Executor, func()) {
		r, sh := tools.NewWorkspaceRegistry(root), shell.New(root)
		r.Register(sh)
		return r, func() { sh.Close() }
	}}
	reg.Register(spawn)
	reg.Register(NewApplyTool(e, g))
	return &writeSession{Engine: e, dir: dir, p: p}
}

func (s *writeSession) a(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(s.dir, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (s *writeSession) noWorktree(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(s.dir, gitpkg.WorktreeDir)); !os.IsNotExist(err) {
		t.Error("worktree left behind")
	}
}

// applyLast, son rapordaki change_id'yi uygulayan bir çağrı üretir.
type applyProvider struct {
	*scriptedProvider
	offered *[]bool // her çağrıda apply_subagent_changes sunuldu mu
}

func (p applyProvider) Complete(ctx context.Context, m []llm.Message, d []llm.ToolDef) (*llm.Completion, error) {
	*p.offered = append(*p.offered, slices.ContainsFunc(d, func(d llm.ToolDef) bool { return d.Function.Name == ApplyToolName }))
	c, err := p.scriptedProvider.Complete(ctx, m, d)
	if err == nil && len(c.Message.ToolCalls) == 1 && c.Message.ToolCalls[0].Function.Arguments == "SON" {
		for _, msg := range m {
			if id := reportChangeID.FindStringSubmatch(msg.Content); id != nil {
				c.Message.ToolCalls = slices.Clone(c.Message.ToolCalls)
				c.Message.ToolCalls[0].Function.Arguments = `{"change_id":"` + id[1] + `"}`
			}
		}
	}
	return c, err
}

func (s *writeSession) run(t *testing.T) *Result {
	t.Helper()
	s.offered = nil
	s.provider = applyProvider{s.p, &s.offered}
	res, err := s.Run(context.Background(), "x")
	if err != nil {
		t.Fatal(err)
	}
	return res
}

var yes, no = []security.Verdict{security.VerdictApprove}, []security.Verdict{security.VerdictDeny}

func TestWriterChangesReachTheWorkspaceOnlyAfterApproval(t *testing.T) {
	var s *writeSession
	ap := &scriptedApprover{answers: [][]security.Verdict{yes}}
	check := ctxApprover(func(ctx context.Context, r []security.ApprovalRequest) ([]security.Response, error) {
		if s.a(t) != "eski\n" {
			t.Error("the workspace changed before the approval")
		}
		return ap.Approve(ctx, r)
	})
	s = newWriteSession(t, check, Config{},
		toolCall("s", SpawnToolName, writeTask),
		toolCall("e", "edit_file", editA), final("- testler geçti"), final("- a.txt değişti"), // alt ajan
		toolCall("u", ApplyToolName, "SON"), final("testler geçti"), final("bitti"))
	res := s.run(t)
	if s.a(t) != "yeni\n" || res.Answer != "bitti" || !strings.Contains(res.Warning, "test yok") {
		t.Fatalf("a.txt=%q res=%+v", s.a(t), res)
	}
	// Tek onay vardır ve farkın tamamını gösterir; oturum boyu izin verilemez.
	if len(ap.asked) != 1 || len(ap.asked[0]) != 1 {
		t.Fatalf("asked = %+v", ap.asked)
	}
	r := ap.asked[0][0]
	if !strings.HasPrefix(r.Detail, "⚠ alt ajan değişikliklerini test etmedi\n") {
		t.Errorf("card does not say that nothing was tested: %q", r.Detail)
	}
	if !strings.Contains(r.Summary, "1 dosya (+1, -1): a.txt") || !strings.Contains(r.Detail, "-eski\n+yeni") || !r.OnceOnly {
		t.Fatalf("card = %+v", r)
	}
	if rep := parseReport(t, lastTool(s.p.calls[4])); rep.Status != "success" || !slices.Equal(rep.ModifiedFiles, []string{"a.txt"}) || !strings.Contains(rep.Next, "NOT in the workspace") {
		t.Fatalf("report = %+v", rep)
	}
	// Uygulama aracı ancak uygulanacak bir sonuç varken sunulur.
	if want := []bool{false, false, false, false, true, true, true}; !slices.Equal(s.offered, want) {
		t.Errorf("apply tool offered = %v, want %v", s.offered, want)
	}
	if m := s.p.calls[3]; !strings.Contains(m[len(m)-1].Content, "did not run any test") {
		t.Errorf("untested claim not questioned: %+v", m[len(m)-1])
	}
	if s.p.calls[1][0].Content != writeAgentPrompt {
		t.Error("wrong sub-agent prompt")
	}
	s.noWorktree(t)
}

type ctxApprover func(context.Context, []security.ApprovalRequest) ([]security.Response, error)

func (f ctxApprover) Approve(ctx context.Context, r []security.ApprovalRequest) ([]security.Response, error) {
	return f(ctx, r)
}

// Alt ajanın komutları, o ana kadarki değişiklikleri kartta gösterir; "s"
// yanıtı sonraki komutları onaysız bırakmaz.
func TestWriterCommandsShowTheUnseenCode(t *testing.T) {
	ap := &scriptedApprover{answers: [][]security.Verdict{{security.VerdictSessionAllow}, yes, {security.VerdictApprove, security.VerdictApprove}, no}}
	touch := func(id string) llm.Message { return toolCall(id, "bash_exec", `{"command":"touch b.txt"}`) }
	both := toolCall("e2", "edit_file", `{"path":"a.txt","old_text":"yeni","new_text":"üçüncü"}`)
	both.ToolCalls = append(both.ToolCalls, touch("t3").ToolCalls...)
	s := newWriteSession(t, ap, Config{},
		toolCall("s", SpawnToolName, writeTask),
		toolCall("e", "edit_file", editA), touch("t1"), touch("t2"), both, final("- tamam"), final("- tamam"),
		toolCall("u", ApplyToolName, "SON"), final("bitti"))
	s.run(t)
	if len(ap.asked) != 4 {
		t.Fatalf("asked %d times, want 4", len(ap.asked))
	}
	for i, reqs := range ap.asked[:2] {
		if r := reqs[0]; !regexp.MustCompile(`^alt ajan [0-9a-f]{4} · bash_exec: touch`).MatchString(r.Summary) || !strings.HasPrefix(r.Detail, "Görev: a.txt'yi değiştir\n") || !strings.Contains(r.Detail, "+yeni") || !r.OnceOnly {
			t.Errorf("card %d = %+v", i, r)
		}
	}
	// Aynı adımdaki düzenleme de karta girer: kod görülmeden komut onaylanmaz.
	if r := ap.asked[2]; len(r) != 2 || r[0].Tool != "edit_file" || !strings.Contains(r[0].Detail, "üçüncü") || r[1].Tool != "bash_exec" {
		t.Errorf("mixed step card = %+v", r)
	}
	if _, err := os.Stat(filepath.Join(s.dir, "b.txt")); err == nil || s.a(t) != "eski\n" {
		t.Error("the sub-agent's work reached the workspace after the user denied it")
	}
}

func TestUnappliedChangesAreNotForgotten(t *testing.T) {
	start := []llm.Message{toolCall("s", SpawnToolName, writeTask), toolCall("e", "edit_file", editA), final("- tamam"), final("- tamam")}
	// Model unutursa bir kez hatırlatılır, ısrar ederse kullanıcı uyarılır.
	s := newWriteSession(t, nil, Config{}, append(start, final("düzelttim"), final("düzelttim"))...)
	res := s.run(t)
	if m := lastMessage(s.p); !strings.Contains(m.Content, "not in the workspace yet") || !strings.Contains(res.Warning, "uygulanmadı") {
		t.Fatalf("message=%q warning=%q", m.Content, res.Warning)
	}
	// Sürdürülen oturum da hatırlar.
	history := slices.Clone(s.Messages())
	history = history[:4] // sistem, istek, çağrı, rapor
	s.p.replies, s.p.calls, s.unapplied, s.hasChanges, s.offered = []llm.Message{final("a"), final("b")}, nil, map[string]bool{}, false, nil
	if res, err := s.Resume(context.Background(), history, ""); err != nil || res.Warning == "" || !s.offered[0] {
		t.Fatalf("res=%+v err=%v", res, err)
	}

	// Kullanıcı reddettiyse karar verilmiştir: hatırlatma da uyarı da yok.
	s = newWriteSession(t, &scriptedApprover{answers: [][]security.Verdict{no}}, Config{},
		append(start, toolCall("u", ApplyToolName, "SON"), final("reddedildi"))...)
	if res := s.run(t); res.Warning != "" || len(s.p.calls) != 6 || s.a(t) != "eski\n" {
		t.Fatalf("res=%+v calls=%d", res, len(s.p.calls))
	}
	history = slices.Clone(s.Messages())
	s.p.replies, s.p.calls, s.unapplied = []llm.Message{final("a")}, nil, map[string]bool{}
	if res, err := s.Resume(context.Background(), history, ""); err != nil || res.Warning != "" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

func TestWriterClaimWithoutChange(t *testing.T) {
	s := newWriteSession(t, nil, Config{},
		toolCall("s", SpawnToolName, writeTask), toolCall("r", "read_file", `{"path":"a.txt"}`), final("- düzelttim"), final("- düzelttim"), final("bitti"))
	res := s.run(t)
	if m := s.p.calls[3]; !strings.Contains(m[len(m)-1].Content, "no file is changed") {
		t.Fatalf("claim not questioned: %+v", m)
	}
	if r := parseReport(t, lastTool(s.p.calls[4])); r.Status != "success" || len(r.ModifiedFiles) != 0 || r.ChangeID != "" || r.Unverified != "" || r.Next != "No file was changed." || res.Warning != "" {
		t.Fatalf("report=%+v warning=%q", r, res.Warning)
	}
}

// Dosya değiştiren alt ajanın adım sınırı da iş ilerledikçe uzar; kullanıcının
// ana oturuma verdiği sınır bunu etkilemez.
func TestWriterStepLimitGrowsWithProgress(t *testing.T) {
	replies := []llm.Message{toolCall("s", SpawnToolName, writeTask)}
	for range SubAgentMaxSteps - 2 {
		replies = append(replies, toolCall("r", "read_file", `{"path":"a.txt"}`))
	}
	replies = append(replies, toolCall("e", "edit_file", editA), toolCall("r", "read_file", `{"path":"a.txt"}`), final("- düzelttim"), final("- düzelttim"), final("bitti"), final("bitti"))
	s := newWriteSession(t, &scriptedApprover{}, Config{MaxSteps: 40}, replies...)
	s.run(t)
	for _, m := range s.Messages() {
		if strings.Contains(m.Content, "change_id") && strings.HasPrefix(m.Content, "<untrusted") {
			if r := parseReport(t, m.Content); r.Status != "success" {
				t.Fatalf("report = %+v", r)
			}
			return
		}
	}
	t.Fatal("no report")
}

func TestUnfinishedWriterOffersPartialChanges(t *testing.T) {
	replies := []llm.Message{toolCall("s", SpawnToolName, writeTask), toolCall("e", "edit_file", editA)}
	for range SubAgentMaxSteps - 1 {
		replies = append(replies, toolCall("r", "read_file", `{"path":"a.txt"}`))
	}
	ap := &scriptedApprover{answers: [][]security.Verdict{yes}}
	s := newWriteSession(t, ap, Config{MaxSteps: 40}, append(replies, toolCall("u", ApplyToolName, "SON"), final("bitti"), final("bitti"))...)
	s.run(t)
	if !strings.Contains(ap.asked[0][0].Summary, "bitiremedi") || s.a(t) != "yeni\n" {
		t.Fatalf("card = %+v", ap.asked[0][0])
	}
	for _, m := range s.Messages() {
		if strings.Contains(m.Content, "change_id") && strings.HasPrefix(m.Content, "<untrusted") {
			if r := parseReport(t, m.Content); r.Status != "failed" || !strings.Contains(r.Next, "did not finish") {
				t.Fatalf("report = %+v", r)
			}
			return
		}
	}
	t.Fatal("no report")
}

// Düşen testler alt ajanın raporunda ve onay kartında görünür.
func TestWriterFailedTestsAreShown(t *testing.T) {
	ap := &scriptedApprover{answers: [][]security.Verdict{yes, yes}}
	s := newWriteSession(t, ap, Config{},
		toolCall("s", SpawnToolName, writeTask),
		toolCall("e", "edit_file", editA), toolCall("t", "bash_exec", `{"command":"go test ./yok"}`), final("- geçti"), final("- geçti"), final("- geçti"),
		toolCall("u", ApplyToolName, "SON"), final("bitti"), final("bitti"))
	s.run(t)
	if d := ap.asked[1][0].Detail; !strings.HasPrefix(d, "⚠ ") || !strings.Contains(d, "go test ./yok") {
		t.Fatalf("card detail = %q", d)
	}
	if r := parseReport(t, lastTool(s.p.calls[6])); !strings.Contains(r.Unverified, "failed") {
		t.Fatalf("report = %+v", r)
	}
}

// Alt ajan onay beklerken süre dolarsa ana oturum "tamamlandı" sayılmaz, duraklar.
func TestWriterApprovalTimeoutPausesTheSession(t *testing.T) {
	for _, want := range []error{security.ErrApprovalTimeout, security.ErrAbandoned} {
		s := newWriteSession(t, &scriptedApprover{err: want}, Config{},
			toolCall("s", SpawnToolName, writeTask), toolCall("t", "bash_exec", `{"command":"touch b"}`), final("bitti"))
		if _, err := s.Run(context.Background(), "x"); !errors.Is(err, want) {
			t.Fatalf("err = %v, want %v", err, want)
		}
		s.noWorktree(t)
	}
}

func TestWriterCancellationCleansUp(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	ap := ctxApprover(func(ctx context.Context, _ []security.ApprovalRequest) ([]security.Response, error) {
		cancel()
		return nil, ctx.Err()
	})
	s := newWriteSession(t, ap, Config{}, toolCall("s", SpawnToolName, writeTask), toolCall("t", "bash_exec", `{"command":"touch b"}`))
	if _, err := s.Run(ctx, "x"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	s.noWorktree(t)
}

func TestApplyRejectsUnknownAndConflicting(t *testing.T) {
	s := newWriteSession(t, nil, Config{}, toolCall("s", SpawnToolName, writeTask), toolCall("e", "edit_file", editA), final("- tamam"), final("- tamam"), final("a"), final("b"))
	s.run(t)
	var id string
	for k := range s.unapplied {
		id = k
	}
	if a := s.tools.Assess(ApplyToolName, `{"change_id":"00000000deadbeef"}`); !errors.Is(a.Err, gitpkg.ErrNoChange) {
		t.Fatalf("unknown id: %v", a.Err)
	}
	os.WriteFile(filepath.Join(s.dir, "a.txt"), []byte("kullanıcı\n"), 0o644)
	if a := s.tools.Assess(ApplyToolName, `{"change_id":"`+id+`"}`); a.Err == nil || !strings.Contains(a.Err.Error(), "CONFLICT") {
		t.Fatalf("conflict not found before asking the user: %v", a.Err)
	}
}

func TestClipDiff(t *testing.T) {
	d := strings.Repeat("+x\n", maxDiffLines)
	if got := clipDiff(d, "CMD"); strings.Contains(got, "CMD") {
		t.Error("short diff clipped")
	}
	if got := clipDiff(d+"+y\n", "CMD"); !strings.Contains(got, "1 satır daha GÖSTERİLMEDİ; tamamı: CMD") {
		t.Errorf("got %q", got[len(got)-80:])
	}
}

// Hiç dosya okumayan ve değiştirmeyen alt ajanın raporu tahmindir.
func TestWriterReportWithoutAnyWorkIsDiscarded(t *testing.T) {
	s := newWriteSession(t, nil, Config{},
		toolCall("s", SpawnToolName, writeTask), final("- ortam bozuk"), final("- ortam bozuk"), final("bitti"))
	s.run(t)
	if r := parseReport(t, lastTool(s.p.calls[3])); r.Status != "failed" || len(r.Summary) != 0 || !strings.Contains(r.Error, "neither read nor changed") {
		t.Fatalf("report = %+v", r)
	}
}
