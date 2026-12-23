package mcp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/syhgorath/agatha/internal/mcp/mcptest"
	"github.com/syhgorath/agatha/internal/redact"
	"github.com/syhgorath/agatha/internal/security"
)

func TestMain(m *testing.M) {
	mcptest.MaybeRun()
	os.Exit(m.Run())
}

const fakeEnv = mcptest.Env

func fakeConfig(mode string) ServerConfig {
	return ServerConfig{Name: "fake", Command: os.Args[0], Env: []string{fakeEnv + "=" + mode}, Deny: []string{"drop_table"}}
}

func open(t *testing.T, cfg ServerConfig, o OpenOptions) *Set {
	t.Helper()
	if o.Dir == "" {
		o.Dir = t.TempDir()
	}
	if o.Redactor == nil {
		o.Redactor = redact.New()
	}
	set, errs := Open(context.Background(), []ServerConfig{cfg}, o)
	if len(errs) > 0 {
		t.Fatalf("Open: %v", errs)
	}
	t.Cleanup(set.Close)
	return set
}

func tool(t *testing.T, set *Set, name string) *Tool {
	t.Helper()
	for _, tl := range set.Tools {
		if tl.name == name {
			return tl
		}
	}
	t.Fatalf("tool %q not registered", name)
	return nil
}

func call(t *testing.T, set *Set, name, args string) (string, error) {
	t.Helper()
	return tool(t, set, name).Execute(context.Background(), args)
}

func TestLegacyServerHandshakeListAndCall(t *testing.T) {
	set := open(t, fakeConfig("legacy"), OpenOptions{})
	if v := set.Servers[0].client.Version(); v != "2025-11-25" {
		t.Fatalf("version = %q, want legacy 2025-11-25", v)
	}
	// İki sayfa izlenmeli, deny listesindeki araç gizlenmeli.
	if got, want := len(set.Tools), len(mcptest.Tools)-1; got != want {
		t.Fatalf("got %d tools, want %d", got, want)
	}
	for _, tl := range set.Tools {
		if tl.name == "drop_table" {
			t.Fatal("denied tool drop_table was registered")
		}
	}
	out, err := call(t, set, "echo", `{"text":"merhaba"}`)
	if err != nil || out != "merhaba" {
		t.Fatalf("echo = %q, %v", out, err)
	}
}

func TestModernServerUsesDiscoverAndMeta(t *testing.T) {
	set := open(t, fakeConfig("modern"), OpenOptions{})
	if v := set.Servers[0].client.Version(); v != ModernVersion {
		t.Fatalf("version = %q, want %s", v, ModernVersion)
	}
	// Sahte sunucu _meta'sız istekleri -32602 ile reddeder.
	out, err := call(t, set, "echo", `{"text":"x"}`)
	if err != nil || out != "x" {
		t.Fatalf("echo = %q, %v", out, err)
	}
	out, err = call(t, set, "stateful", `{}`)
	if err != nil || out != `state "opaque-1"` {
		t.Fatalf("stateful = %q, %v; requestState must be echoed back", out, err)
	}
	_, err = call(t, set, "elicit", `{}`)
	if !errors.Is(err, ErrInputRequired) {
		t.Fatalf("elicit err = %v, want ErrInputRequired", err)
	}
}

func TestSilentLegacyServerFallsBackAfterProbe(t *testing.T) {
	old := probeTimeout
	probeTimeout = 100 * time.Millisecond
	t.Cleanup(func() { probeTimeout = old })
	set := open(t, fakeConfig("silent"), OpenOptions{})
	if v := set.Servers[0].client.Version(); v != "2025-11-25" {
		t.Fatalf("version = %q", v)
	}
}

func TestUnsupportedModernVersionDoesNotFallBack(t *testing.T) {
	_, errs := Open(context.Background(), []ServerConfig{fakeConfig("badversion")}, OpenOptions{Dir: t.TempDir()})
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "does not support protocol") {
		t.Fatalf("errs = %v", errs)
	}
}

func TestStartFailureReportsRedactedStderr(t *testing.T) {
	_, errs := Open(context.Background(), []ServerConfig{fakeConfig("crash-start")}, OpenOptions{Dir: t.TempDir(), Redactor: redact.New()})
	if len(errs) != 1 {
		t.Fatalf("errs = %v", errs)
	}
	msg := errs[0].Error()
	if !strings.Contains(msg, "config missing") {
		t.Errorf("error does not show server stderr: %s", msg)
	}
	if strings.Contains(msg, mcptest.Secret) {
		t.Errorf("stderr secret not redacted: %s", msg)
	}
}

func TestNonJSONStdoutIsIgnored(t *testing.T) {
	set := open(t, fakeConfig("noisy"), OpenOptions{})
	if out, err := call(t, set, "echo", `{"text":"ok"}`); err != nil || out != "ok" {
		t.Fatalf("echo = %q, %v", out, err)
	}
}

func TestToolErrorResultIsAnError(t *testing.T) {
	set := open(t, fakeConfig("legacy"), OpenOptions{})
	_, err := call(t, set, "fail", `{}`)
	if err == nil || !strings.Contains(err.Error(), "database is locked") || !strings.Contains(err.Error(), "mcp:fake:fail") {
		t.Fatalf("err = %v", err)
	}
	// Sunucu yanıt verdi: devre kesici saymamalı.
	if e := set.Servers[0].breaker.Allow(); e != nil {
		t.Fatal(e)
	}
}

func TestServerRequestsAreAnswered(t *testing.T) {
	set := open(t, fakeConfig("legacy"), OpenOptions{})
	out, err := call(t, set, "ping.first", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if want := "sampling: error -32601; ping: result {}"; out != want {
		t.Fatalf("out = %q, want %q", out, want)
	}
	if tool(t, set, "ping.first").Definition().Function.Name != "mcp__fake__ping_first" {
		t.Fatal("function name not sanitized")
	}
}

func TestTimeoutsOpenBreaker(t *testing.T) {
	set := open(t, fakeConfig("legacy"), OpenOptions{})
	set.Servers[0].timeout = 100 * time.Millisecond
	for i := 0; i < BreakerThreshold; i++ {
		_, err := call(t, set, "slow", `{}`)
		if err == nil || !strings.Contains(err.Error(), "did not answer") {
			t.Fatalf("call %d: err = %v", i, err)
		}
	}
	start := time.Now()
	_, err := call(t, set, "echo", `{"text":"x"}`)
	if !errors.Is(err, ErrServerUnavailable) {
		t.Fatalf("err = %v, want ErrServerUnavailable", err)
	}
	if time.Since(start) > 50*time.Millisecond {
		t.Fatal("open breaker should fail fast")
	}
}

func TestCanceledCallDoesNotCountAsFailure(t *testing.T) {
	set := open(t, fakeConfig("legacy"), OpenOptions{})
	for i := 0; i < BreakerThreshold+1; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		_, err := tool(t, set, "slow").Execute(ctx, `{}`)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v", err)
		}
	}
	if out, err := call(t, set, "echo", `{"text":"still"}`); err != nil || out != "still" {
		t.Fatalf("echo = %q, %v; user cancellation must not open the breaker", out, err)
	}
}

func TestCrashedServerIsRestarted(t *testing.T) {
	set := open(t, fakeConfig("legacy"), OpenOptions{})
	if _, err := call(t, set, "crash", `{}`); !errors.Is(err, ErrServerExited) {
		t.Fatalf("crash err = %v", err)
	}
	if out, err := call(t, set, "echo", `{"text":"back"}`); err != nil || out != "back" {
		t.Fatalf("echo after crash = %q, %v", out, err)
	}
}

func TestServerEnvironmentIsMinimal(t *testing.T) {
	cfg := fakeConfig("legacy")
	cfg.Env = append(cfg.Env, "PROJECT_TOKEN", "MISSING_ONE")
	env := map[string]string{"PATH": "/usr/bin", "OPENAI_API_KEY": "x", "PROJECT_TOKEN": "y", "AWS_SECRET_ACCESS_KEY": "z"}
	set := open(t, cfg, OpenOptions{Getenv: func(k string) (string, bool) { v, ok := env[k]; return v, ok }})
	out, err := call(t, set, "env", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	names := strings.Split(out, ",")
	for _, bad := range []string{"OPENAI_API_KEY", "AWS_SECRET_ACCESS_KEY", "MISSING_ONE"} {
		for _, n := range names {
			if n == bad {
				t.Errorf("%s leaked to the MCP server", bad)
			}
		}
	}
	for _, want := range []string{"PATH", "PROJECT_TOKEN", fakeEnv} {
		if !strings.Contains(","+out+",", ","+want+",") {
			t.Errorf("%s not passed; env = %s", want, out)
		}
	}
}

func TestDescriptionIsMarkedAndRedacted(t *testing.T) {
	set := open(t, fakeConfig("legacy"), OpenOptions{})
	d := tool(t, set, "leak").Definition().Function.Description
	if strings.Contains(d, mcptest.Secret) {
		t.Fatalf("secret in description: %s", d)
	}
	if !strings.HasPrefix(d, `[external MCP tool leak from server "fake"]`) {
		t.Fatalf("description not marked as external: %s", d)
	}
}

func TestAssessPermissions(t *testing.T) {
	cfg := fakeConfig("legacy")
	cfg.Allow = []string{"echo"}
	set := open(t, cfg, OpenOptions{Redactor: redact.New()})

	a := tool(t, set, "echo").Assess(`{"text":"hi"}`)
	if a.Decision != security.PolicyAllowed {
		t.Fatalf("allowed tool decision = %v", a.Decision)
	}
	a = tool(t, set, "env").Assess(`{"token":"` + mcptest.Secret + `"}`)
	if a.Decision != security.PolicyRequiresApproval || a.OnceOnly || a.Scope != nil {
		t.Fatalf("unlisted tool: %+v", a)
	}
	if !strings.HasPrefix(a.Summary, "mcp:fake:env ") {
		t.Fatalf("summary = %q, want mcp:<server>:<tool> key", a.Summary)
	}
	if strings.Contains(a.Summary+a.Detail, mcptest.Secret) {
		t.Fatalf("secret shown on approval card: %s / %s", a.Summary, a.Detail)
	}
	if a := tool(t, set, "env").Assess(`[1,2]`); a.Err == nil {
		t.Fatal("non-object arguments must be rejected")
	}
}

func TestReadOnlyRegistersOnlyAllowedTools(t *testing.T) {
	cfg := fakeConfig("legacy")
	cfg.Allow = []string{"echo", "rich"}
	set := open(t, cfg, OpenOptions{ReadOnly: true})
	if len(set.Tools) != 2 {
		var names []string
		for _, tl := range set.Tools {
			names = append(names, tl.name)
		}
		t.Fatalf("read-only tools = %v, want only allow-listed", names)
	}
}

func TestToolsListExposesOnlyListedTools(t *testing.T) {
	cfg := fakeConfig("legacy")
	cfg.Tools = []string{"echo", "env", "drop_table"}
	cfg.Allow = []string{"echo"}
	set := open(t, cfg, OpenOptions{})
	var names []string
	for _, tl := range set.Tools {
		names = append(names, tl.name)
	}
	// drop_table tools'ta olsa da deny'da: gizli kalır.
	if strings.Join(names, ",") != "echo,env" {
		t.Fatalf("tools = %v, want only echo,env", names)
	}
	if !tool(t, set, "echo").Allowed() || tool(t, set, "env").Allowed() {
		t.Fatal("allow must still decide approval inside the tools list")
	}
}

func TestFormatMixedContent(t *testing.T) {
	set := open(t, fakeConfig("legacy"), OpenOptions{})
	out, err := call(t, set, "rich", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"hello", "[image image/png omitted", `[resource link "x": file:///x.txt]`, "[resource file:///y.txt]\ninline"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %q", want, out)
		}
	}
	if strings.Contains(out, "aGVsbG8=") {
		t.Error("binary data passed to the model")
	}
}

func TestCloseStopsServer(t *testing.T) {
	set, errs := Open(context.Background(), []ServerConfig{fakeConfig("legacy")}, OpenOptions{Dir: t.TempDir()})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	c := set.Servers[0].client
	set.Close()
	select {
	case <-c.waitDone:
	default:
		t.Fatal("server process still running after Close")
	}
	if _, err := set.Tools[0].Execute(context.Background(), `{}`); err == nil {
		t.Fatal("call after Close must fail, not restart the server")
	}
}

// --- yapılandırma ---

func writeConfig(t *testing.T, body string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "mcp.json")
	if err := os.WriteFile(p, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadConfig(t *testing.T) {
	if c, err := Load(filepath.Join(t.TempDir(), "yok.json")); c != nil || err != nil {
		t.Fatalf("missing file: %v, %v", c, err)
	}
	p := writeConfig(t, `{"servers":{"proje-a":{"command":"x","allow":["a"]}}}`, 0o600)
	c, err := Load(p)
	if err != nil || c.Servers["proje-a"].Name != "proje-a" {
		t.Fatalf("Load = %+v, %v", c, err)
	}
	if _, err := Load(writeConfig(t, `{"servers":{"a":{"command":"x"}}}`, 0o666)); !errors.Is(err, ErrInsecureConfig) {
		t.Fatalf("world-writable config: err = %v", err)
	}
	for _, bad := range []string{
		`{"servers":{"a_b":{"command":"x"}}}`,
		`{"servers":{"a":{"command":""}}}`,
		`{"servers":{"a":{"command":"x","transport":"http"}}}`,
		`{"servers":{"a":{"command":"x","comand":"y"}}}`,
		`{"servers":{"a":{"command":"x","env":["BAD-NAME"]}}}`,
		`{"servers":{"a":{"command":"x","tools":["*"]}}}`,
		`{"servers":{"a":{"command":"x","tools":[""]}}}`,
	} {
		if _, err := Load(writeConfig(t, bad, 0o600)); err == nil {
			t.Errorf("accepted invalid config %s", bad)
		}
	}
}

func TestForWorkspace(t *testing.T) {
	base := t.TempDir()
	projA := filepath.Join(base, "proje-a")
	projB := filepath.Join(base, "proje-b")
	for _, d := range []string{filepath.Join(projA, "alt"), projB} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(base, "link-a")
	if err := os.Symlink(projA, link); err != nil {
		t.Fatal(err)
	}
	c := &Config{Servers: map[string]ServerConfig{
		"a":      {Command: "x", Workspaces: []string{projA}},
		"global": {Command: "x"},
		"off":    {Command: "x", Disabled: true},
	}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	names := func(root string) string {
		var n []string
		for _, s := range c.ForWorkspace(root) {
			n = append(n, s.Name)
		}
		return strings.Join(n, ",")
	}
	for root, want := range map[string]string{
		projA:                       "a,global",
		filepath.Join(projA, "alt"): "a,global",
		link:                        "a,global",
		projB:                       "global",
		projA + "-kopya":            "global",
	} {
		if got := names(root); got != want {
			t.Errorf("ForWorkspace(%s) = %q, want %q", root, got, want)
		}
	}
}
