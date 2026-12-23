package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/syhgorath/agatha/internal/audit"
	"github.com/syhgorath/agatha/internal/events"
	"github.com/syhgorath/agatha/internal/events/types"
	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/redact"
	"github.com/syhgorath/agatha/internal/security"
)

var (
	approve = security.VerdictApprove
	deny    = security.VerdictDeny
	session = security.VerdictSessionAllow
)

func calls(cs ...[2]string) llm.Message {
	m := llm.Message{Role: llm.RoleAssistant}
	for i, c := range cs {
		m.ToolCalls = append(m.ToolCalls, llm.ToolCall{ID: "c" + string(rune('1'+i)), Type: "function",
			Function: llm.FunctionCall{Name: c[0], Arguments: c[1]}})
	}
	return m
}

func final(s string) llm.Message { return llm.Message{Role: llm.RoleAssistant, Content: s} }

// toolReplies, modele giden son istekteki araç yanıtlarını çağrı sırasıyla döner.
func toolReplies(p *scriptedProvider, request int) []string {
	var out []string
	for _, m := range p.calls[request] {
		if m.Role == llm.RoleTool {
			out = append(out, m.Content)
		}
	}
	return out
}

func TestApprovalBatchDependentCancel(t *testing.T) {
	// Tek adımda üç çağrı: okuma (onaysız), düzenleme A, düzenleme B.
	// Kullanıcı A'yı reddeder, B'yi onaylar; B, A'ya bağlı olduğu için iptal edilmeli.
	p := &scriptedProvider{replies: []llm.Message{
		calls([2]string{"read_file", "r"}, [2]string{"edit_file", "A"}, [2]string{"edit_file", "B"}),
		final("ok"),
	}}
	tools := &fakeTools{outputs: map[string]string{"read_file": "data", "edit_file": "done"}}
	ap := &scriptedApprover{answers: [][]security.Verdict{{deny, approve}}}
	bus := events.NewBus()
	var approvalEvents []types.ApprovalRequested
	var states []types.State
	bus.Subscribe(types.KindApprovalRequested, func(_ context.Context, ev types.Envelope) error {
		approvalEvents = append(approvalEvents, ev.Payload.(types.ApprovalRequested))
		return nil
	})
	bus.Subscribe(types.KindStateChanged, func(_ context.Context, ev types.Envelope) error {
		states = append(states, ev.Payload.(types.StateChanged).To)
		return nil
	})

	if _, err := New(p, tools, bus, Config{Approver: ap}).Run(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}

	if len(ap.asked) != 1 || len(ap.asked[0]) != 2 || ap.asked[0][0].Summary != "edit_file A" {
		t.Fatalf("expected one batch card with 2 items, got %+v", ap.asked)
	}
	if len(approvalEvents) != 1 || len(approvalEvents[0].Items) != 2 {
		t.Fatalf("approval events = %+v", approvalEvents)
	}
	if strings.Join(tools.executed, "|") != "read_file r" {
		t.Fatalf("executed = %v", tools.executed)
	}
	replies := toolReplies(p, 1)
	if !strings.Contains(replies[0], "data") || !strings.Contains(replies[1], "the user denied this call") || !strings.Contains(replies[2], "CANCELLED") {
		t.Fatalf("replies = %q", replies)
	}
	if !containsState(states, types.StateWaitingApproval) {
		t.Fatalf("WAITING_APPROVAL not entered: %v", states)
	}
}

func TestApprovalFailureCancelsLaterEdits(t *testing.T) {
	// A onaylanır ama çalışırken başarısız olur; onaylanmış B iptal edilmeli.
	p := &scriptedProvider{replies: []llm.Message{
		calls([2]string{"edit_file", "fail"}, [2]string{"edit_file", "B"}),
		final("ok"),
		final("ok: düzenleme yapılamadı"), // başarısız değişiklik sonrası uyarıya cevap
	}}
	tools := &fakeTools{outputs: map[string]string{"edit_file": "done"}}
	ap := &scriptedApprover{answers: [][]security.Verdict{{approve, approve}}}
	if _, err := New(p, tools, nil, Config{Approver: ap}).Run(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(tools.executed, "|") != "edit_file fail" {
		t.Fatalf("executed = %v", tools.executed)
	}
	if r := toolReplies(p, 1); !strings.Contains(r[0], "disk full") || !strings.Contains(r[1], "CANCELLED") {
		t.Fatalf("replies = %q", r)
	}
}

func TestAssessErrorIsNotShownToUser(t *testing.T) {
	// Geçersiz düzenleme kullanıcıya sorulmaz; sonrasındaki düzenleme de iptal edilir.
	p := &scriptedProvider{replies: []llm.Message{
		calls([2]string{"edit_file", "bad"}, [2]string{"edit_file", "B"}),
		final("ok"),
		final("ok: düzenleme yapılamadı"), // başarısız değişiklik sonrası uyarıya cevap
	}}
	tools := &fakeTools{}
	ap := &scriptedApprover{}
	if _, err := New(p, tools, nil, Config{Approver: ap}).Run(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	if len(ap.asked) != 0 || len(tools.executed) != 0 {
		t.Fatalf("asked=%v executed=%v", ap.asked, tools.executed)
	}
	if r := toolReplies(p, 1); !strings.Contains(r[0], "old_text not found") || !strings.Contains(r[1], "CANCELLED") {
		t.Fatalf("replies = %q", r)
	}
}

// E06'nın deny kısmı: reddedilen çağrı aynen tekrarlanırsa kullanıcıya hiç
// gösterilmeden reddedilir; farklı bir çağrı yine sorulur.
func TestDeniedCallIsNotAskedAgain(t *testing.T) {
	p := &scriptedProvider{replies: []llm.Message{
		calls([2]string{"edit_file", "A"}),
		calls([2]string{"edit_file", "A"}),
		calls([2]string{"edit_file", "A2"}),
		final("ok"),
	}}
	tools := &fakeTools{outputs: map[string]string{"edit_file": "done"}}
	ap := &scriptedApprover{answers: [][]security.Verdict{{deny}, {approve}}}
	if _, err := New(p, tools, nil, Config{Approver: ap}).Run(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	if len(ap.asked) != 2 || ap.asked[1][0].Summary != "edit_file A2" {
		t.Fatalf("asked = %+v", ap.asked)
	}
	if r := toolReplies(p, 2); !strings.Contains(r[1], "already denied this exact call") {
		t.Fatalf("repeat reply = %q", r)
	}
	if strings.Join(tools.executed, "|") != "edit_file A2" {
		t.Fatalf("executed = %v", tools.executed)
	}
}

func TestSessionAllowSkipsLaterApprovals(t *testing.T) {
	p := &scriptedProvider{replies: []llm.Message{
		calls([2]string{"edit_file", "A"}),
		calls([2]string{"edit_file", "B"}),
		final("ok"),
	}}
	tools := &fakeTools{outputs: map[string]string{"edit_file": "done"}}
	ap := &scriptedApprover{answers: [][]security.Verdict{{session}}}
	if _, err := New(p, tools, nil, Config{Approver: ap}).Run(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	if len(ap.asked) != 1 || strings.Join(tools.executed, "|") != "edit_file A|edit_file B" {
		t.Fatalf("asked=%d executed=%v", len(ap.asked), tools.executed)
	}
}

func TestBlockedAndDefaultDeny(t *testing.T) {
	p := &scriptedProvider{replies: []llm.Message{
		calls([2]string{"nuke", "/"}, [2]string{"edit_file", "A"}),
		final("ok"),
	}}
	tools := &fakeTools{}
	// Approver verilmedi: varsayılan DenyAll. Engelli çağrı ise hiç sorulmaz.
	if _, err := New(p, tools, nil, Config{}).Run(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	r := toolReplies(p, 1)
	if !strings.Contains(r[0], "blocked by the security policy") || !strings.Contains(r[1], "CANCELLED") || len(tools.executed) != 0 {
		t.Fatalf("replies=%q executed=%v", r, tools.executed)
	}
}

func TestApproverErrorAndBadVerdicts(t *testing.T) {
	boom := errors.New("terminal gone")
	p := &scriptedProvider{replies: []llm.Message{calls([2]string{"edit_file", "A"})}}
	e := New(p, &fakeTools{}, nil, Config{Approver: &scriptedApprover{err: boom}})
	if _, err := e.Run(context.Background(), "x"); !errors.Is(err, boom) || e.State() != types.StateError {
		t.Fatalf("err=%v state=%s", err, e.State())
	}

	// Yanlış sayıda karar dönen onaylayıcı: güvenli tarafta reddedilir.
	p = &scriptedProvider{replies: []llm.Message{calls([2]string{"edit_file", "A"}, [2]string{"edit_file", "B"}), final("ok")}}
	tools := &fakeTools{outputs: map[string]string{"edit_file": "done"}}
	if _, err := New(p, tools, nil, Config{Approver: &scriptedApprover{answers: [][]security.Verdict{{approve}}}}).Run(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	if len(tools.executed) != 0 {
		t.Fatalf("executed with malformed verdicts: %v", tools.executed)
	}
}

func TestRedactionAndAudit(t *testing.T) {
	secretFile := "DB_PASSWORD=hunter2hunter2\n-----BEGIN RSA PRIVATE KEY-----\nMIIEpAIB\n-----END RSA PRIVATE KEY-----\nmy-env-api-key-value"
	p := &scriptedProvider{replies: []llm.Message{
		calls([2]string{"read_file", `{"path":".env"}`}, [2]string{"edit_file", "PASSWORD=hunter2hunter2"}),
		final("ok"),
	}}
	tools := &fakeTools{outputs: map[string]string{"read_file": secretFile, "edit_file": "done"}}
	ap := &scriptedApprover{answers: [][]security.Verdict{{approve}}}
	var log bytes.Buffer
	cfg := Config{Approver: ap, Redactor: redact.New("my-env-api-key-value"), Audit: audit.New(&log), SessionID: "s1", Model: "m"}
	if _, err := New(p, tools, nil, cfg).Run(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}

	// Modele giden hiçbir mesajda sır kalmamalı.
	for _, m := range p.calls[1] {
		for _, secret := range []string{"hunter2hunter2", "MIIEpAIB", "my-env-api-key-value"} {
			if strings.Contains(m.Content, secret) {
				t.Fatalf("secret %q leaked to model in %s message: %q", secret, m.Role, m.Content)
			}
		}
	}
	// Onay kartındaki özet de redakte edilmeli.
	if s := ap.asked[0][0].Summary; strings.Contains(s, "hunter2") {
		t.Fatalf("secret in approval card: %q", s)
	}

	var records []audit.Record
	for _, line := range strings.Split(strings.TrimSpace(log.String()), "\n") {
		var r audit.Record
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(line, "hunter2") {
			t.Fatalf("secret in audit log: %s", line)
		}
		records = append(records, r)
	}
	var events []string
	for _, r := range records {
		if r.SessionID != "s1" {
			t.Fatalf("missing session id: %+v", r)
		}
		events = append(events, r.Event+":"+r.Tool+":"+r.Verdict+":"+r.Outcome)
	}
	want := "session_start:::|llm_call:::|token_usage_drift:::warning|approval:edit_file:approve:|tool_call:read_file:auto:ok|tool_call:edit_file:approve:ok|llm_call:::|session_end:::ok"
	if got := strings.Join(events, "|"); got != want {
		t.Fatalf("audit events:\n got %s\nwant %s", got, want)
	}
	if records[4].Redactions != 3 { // 4: read_file tool_call (token_usage_drift kaydından sonra)
		t.Fatalf("read_file redactions = %d, want 3", records[4].Redactions)
	}
	if records[1].TokenCountSource != "provider" {
		t.Fatalf("token source = %q", records[1].TokenCountSource)
	}
}

func containsState(states []types.State, s types.State) bool {
	for _, x := range states {
		if x == s {
			return true
		}
	}
	return false
}

func TestEditedCommandIsExecutedAndReported(t *testing.T) {
	p := &scriptedProvider{replies: []llm.Message{calls([2]string{"cmd", "go test ./..."}), final("ok")}}
	tools := &fakeTools{outputs: map[string]string{"cmd": "PASS"}}
	ap := &scriptedApprover{answers: [][]security.Verdict{{security.VerdictEdit}}, edits: [][]string{{"go test ./calc"}}}
	var log bytes.Buffer
	if _, err := New(p, tools, nil, Config{Approver: ap, Audit: audit.New(&log)}).Run(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	if ap.asked[0][0].EditValue != "go test ./..." {
		t.Fatalf("edit value not offered: %+v", ap.asked[0][0])
	}
	if strings.Join(tools.executed, "|") != "cmd go test ./calc" {
		t.Fatalf("executed = %v", tools.executed)
	}
	if r := toolReplies(p, 1); !strings.HasPrefix(r[0], "<untrusted_tool_output tool=\"cmd\">\nNOTE: the user edited this call before approving it. It was executed as: go test ./calc\nPASS") {
		t.Fatalf("reply = %q", r[0])
	}
	// Audit: düzenlenen ve özgün argüman yan yana.
	if !strings.Contains(log.String(), `"verdict":"user_edited"`) || !strings.Contains(log.String(), `"args":"go test ./calc"`) ||
		!strings.Contains(log.String(), `"detail":"original: go test ./..."`) {
		t.Fatalf("audit = %s", log.String())
	}
}

func TestEditCannotUnblockCommand(t *testing.T) {
	// Kullanıcı düzenleyerek onaylasa bile düzenlenen komut yeniden denetlenir.
	p := &scriptedProvider{replies: []llm.Message{calls([2]string{"cmd", "make"}), final("ok")}}
	tools := &fakeTools{outputs: map[string]string{"cmd": "x"}}
	ap := &scriptedApprover{answers: [][]security.Verdict{{security.VerdictEdit}}, edits: [][]string{{"forbidden thing"}}}
	if _, err := New(p, tools, nil, Config{Approver: ap}).Run(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	if len(tools.executed) != 0 || !strings.Contains(toolReplies(p, 1)[0], "blocked by the security policy") {
		t.Fatalf("executed=%v reply=%q", tools.executed, toolReplies(p, 1))
	}
}

func TestEditOnNonEditableToolDenies(t *testing.T) {
	p := &scriptedProvider{replies: []llm.Message{calls([2]string{"edit_file", "A"}), final("ok")}}
	tools := &fakeTools{outputs: map[string]string{"edit_file": "done"}}
	ap := &scriptedApprover{answers: [][]security.Verdict{{security.VerdictEdit}}, edits: [][]string{{"B"}}}
	if _, err := New(p, tools, nil, Config{Approver: ap}).Run(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	if len(tools.executed) != 0 {
		t.Fatalf("executed = %v", tools.executed)
	}
}

func TestScopedSessionAllow(t *testing.T) {
	// "go test ./..." için oturum izni: alt paket testleri sorulmaz; yeni bayrak
	// ya da başka bir komut yine sorulur.
	p := &scriptedProvider{replies: []llm.Message{
		calls([2]string{"cmd", "go test ./..."}),
		calls([2]string{"cmd", "go test ./internal/..."}),
		calls([2]string{"cmd", "go test -v ./..."}),
		calls([2]string{"cmd", "go build ./..."}),
		final("ok"),
	}}
	tools := &fakeTools{outputs: map[string]string{"cmd": "ok"}}
	ap := &scriptedApprover{answers: [][]security.Verdict{{session}, {approve}, {approve}}}
	if _, err := New(p, tools, nil, Config{Approver: ap}).Run(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	var asked []string
	for _, a := range ap.asked {
		asked = append(asked, a[0].Summary)
	}
	if strings.Join(asked, "|") != "cmd go test ./...|cmd go test -v ./...|cmd go build ./..." {
		t.Fatalf("asked = %v", asked)
	}
	if len(tools.executed) != 4 {
		t.Fatalf("executed = %v", tools.executed)
	}
}

func TestSessionAllowOnMetacharCommandIsOnceOnly(t *testing.T) {
	p := &scriptedProvider{replies: []llm.Message{
		calls([2]string{"cmd", "make | tee log"}),
		calls([2]string{"cmd", "make | tee log"}),
		final("ok"),
	}}
	tools := &fakeTools{outputs: map[string]string{"cmd": "ok"}}
	ap := &scriptedApprover{answers: [][]security.Verdict{{session}, {approve}}}
	if _, err := New(p, tools, nil, Config{Approver: ap}).Run(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	if len(ap.asked) != 2 {
		t.Fatalf("metachar command must be asked again, asked %d times", len(ap.asked))
	}
}

func TestToolErrorKeepsOutput(t *testing.T) {
	p := &scriptedProvider{replies: []llm.Message{calls([2]string{"read_file", "fail"}), final("ok")}}
	tools := &fakeTools{outputs: map[string]string{"read_file": "x"}}
	if _, err := New(p, tools, nil, Config{}).Run(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	if r := toolReplies(p, 1)[0]; !strings.Contains(r, "partial output\nERROR: disk full") {
		t.Fatalf("reply = %q", r)
	}
}

// Oturum izni verilemeyen çağrı onay isteğinde işaretlenir; arayüz "[s]"
// seçeneğini buna göre gizler.
func TestApprovalRequestCarriesOnceOnly(t *testing.T) {
	p := &scriptedProvider{replies: []llm.Message{
		calls([2]string{"cmd", "cat a | wc -l"}, [2]string{"cmd", "go test ./..."}),
		final("ok"),
	}}
	ap := &scriptedApprover{answers: [][]security.Verdict{{approve, approve}}}
	if _, err := New(p, &fakeTools{outputs: map[string]string{"cmd": "x"}}, nil, Config{Approver: ap}).Run(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	if len(ap.asked) != 1 || !ap.asked[0][0].OnceOnly || ap.asked[0][1].OnceOnly {
		t.Fatalf("once-only flags = %+v", ap.asked)
	}
}
