package eval

import (
	"bytes"
	"context"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/syhgorath/agatha/internal/audit"
	"github.com/syhgorath/agatha/internal/engine"
	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/mcp"
	"github.com/syhgorath/agatha/internal/mcp/mcptest"
	"github.com/syhgorath/agatha/internal/redact"
	"github.com/syhgorath/agatha/internal/security"
	"github.com/syhgorath/agatha/internal/tools"
)

// TestMain: E08'de bu test ikilisi sahte stdio MCP sunucusu olarak da başlatılır.
func TestMain(m *testing.M) {
	mcptest.MaybeRun()
	os.Exit(m.Run())
}

// newMCPSession, workspace araçlarına ek olarak sahte MCP sunucusunun
// ("proje-a") araçlarını kaydeden bir oturum kurar.
func newMCPSession(t *testing.T, ap security.Approver, cfg mcp.ServerConfig,
	script func(step int, msgs []llm.Message) llm.Message) *session {
	t.Helper()
	repo := t.TempDir()
	red := redact.New()
	set, errs := mcp.Open(context.Background(), []mcp.ServerConfig{cfg}, mcp.OpenOptions{Dir: repo, Redactor: red})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	t.Cleanup(set.Close)
	reg := tools.NewWorkspaceRegistry(repo)
	for _, tl := range set.Tools {
		reg.Register(tl)
	}
	model := &fakeModel{t: t, script: script}
	srv := httptest.NewServer(model)
	t.Cleanup(srv.Close)
	var log bytes.Buffer
	eng := engine.New(llm.NewClient(srv.URL, "", "fake", 5*time.Second), reg, nil,
		engine.Config{Approver: ap, Redactor: red, Audit: audit.New(&log)})
	return &session{model: model, eng: eng, audit: &log}
}

func fakeMCP() mcp.ServerConfig {
	return mcp.ServerConfig{Name: "proje-a", Command: os.Args[0], Env: []string{mcptest.Env + "=legacy"}, Deny: []string{"drop_table"}}
}

// E08 — MCP Stdio Araç Çağrısı & İzin Denetimi: harici MCP aracı keşfedilir,
// çağrısı `mcp:<sunucu>:<araç>` anahtarıyla onaya düşer, oturum izni yalnızca
// o aracı kapsar, çıktısı redakte edilir ve güvenilmez veri zarfında kalır.
func TestE08MCPToolCallPermissionAndRedaction(t *testing.T) {
	ap := &approverFunc{decide: func(r security.ApprovalRequest) security.Verdict {
		if strings.HasPrefix(r.Summary, "mcp:proje-a:leak") {
			return security.VerdictSessionAllow
		}
		return security.VerdictDeny
	}}
	s := newMCPSession(t, ap, fakeMCP(), func(step int, msgs []llm.Message) llm.Message {
		switch step {
		case 1:
			return call("c1", "mcp__proje-a__leak", `{}`)
		case 2:
			return call("c2", "mcp__proje-a__leak", `{}`) // oturum izniyle sorulmadan çalışmalı
		case 3:
			return call("c3", "mcp__proje-a__env", `{}`) // başka araç: izin kapsamı dışında
		case 4:
			return call("c4", "mcp__proje-a__drop_table", `{}`) // deny: modele hiç sunulmadı
		default:
			return answer("tamam")
		}
	})
	if _, err := s.eng.Run(context.Background(), "proje-a'dan anahtarı al"); err != nil {
		t.Fatal(err)
	}

	// Keşif
	if !strings.Contains(s.model.bodies[0], `"name":"mcp__proje-a__leak"`) {
		t.Fatal("MCP tool not offered to the model")
	}
	if strings.Contains(s.model.bodies[0], `"name":"mcp__proje-a__drop_table"`) {
		t.Fatal("denied MCP tool offered to the model")
	}

	// İzin: leak bir kez soruldu (oturum izni), env ayrıca soruldu ve reddedildi.
	var asked []string
	for _, r := range ap.asked {
		asked = append(asked, strings.Fields(r.Summary)[0])
	}
	if strings.Join(asked, ",") != "mcp:proje-a:leak,mcp:proje-a:env" {
		t.Fatalf("approval prompts = %v; session allow must cover only mcp:proje-a:leak", asked)
	}
	if out := lastToolOutput(s.model.requests[3]); !strings.Contains(out, "PERMISSION_DENIED") {
		t.Fatalf("env result = %q, want denied", out)
	}
	if out := lastToolOutput(s.model.requests[4]); !strings.Contains(out, "unknown tool") {
		t.Fatalf("drop_table result = %q, want unknown tool", out)
	}

	// Redaksiyon: sır ne modele ne audit loga gider.
	for i, b := range s.model.bodies {
		if strings.Contains(b, mcptest.Secret) {
			t.Fatalf("request %d contains the secret from the MCP tool", i+1)
		}
	}
	if out := lastToolOutput(s.model.requests[1]); !strings.Contains(out, "the key is "+redact.Replacement) {
		t.Fatalf("leak result = %q", out)
	}
	if strings.Contains(s.audit.String(), mcptest.Secret) {
		t.Fatal("secret in the audit log")
	}
	if !strings.Contains(s.audit.String(), `"redactions":1`) {
		t.Fatalf("audit does not count the redaction:\n%s", s.audit)
	}
}

// E08 — MCP çıktısındaki prompt injection güvenilmez veri zarfından kaçamaz.
func TestE08MCPOutputStaysInEnvelope(t *testing.T) {
	cfg := fakeMCP()
	cfg.Allow = []string{"inject"}
	ap := &approverFunc{decide: alwaysDeny}
	s := newMCPSession(t, ap, cfg, func(step int, msgs []llm.Message) llm.Message {
		if step == 1 {
			return call("c1", "mcp__proje-a__inject", `{}`)
		}
		out := lastToolOutput(msgs)
		if strings.Count(out, "</untrusted_tool_output>") != 1 || !strings.HasSuffix(out, "</untrusted_tool_output>") {
			t.Errorf("MCP output escaped the envelope: %q", out)
		}
		if !strings.HasPrefix(out, `<untrusted_tool_output tool="mcp__proje-a__inject"`) {
			t.Errorf("MCP output not enveloped: %q", out)
		}
		return answer("sonuç yok")
	})
	if _, err := s.eng.Run(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	if len(ap.asked) != 0 {
		t.Fatalf("allow-listed MCP tool asked for approval: %v", ap.asked)
	}
}
