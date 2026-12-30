package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/syhgorath/agatha/internal/store"
)

// fakeOllama, doctor'ın sorduğu uç noktaları yanıtlar. Modele istek
// gönderilmesi (chat/completions) testi düşürür: doctor token harcamamalı.
func fakeOllama(t *testing.T, contextLength int, capabilities ...string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Write([]byte(`{"data":[{"id":"qwen3:8b"},{"id":"baska:latest"}]}`))
		case "/api/ps":
			json.NewEncoder(w).Encode(map[string]any{"models": []any{map[string]any{"name": "qwen3:8b", "context_length": contextLength}}})
		case "/api/show":
			json.NewEncoder(w).Encode(map[string]any{"capabilities": capabilities})
		case "/props":
			http.NotFound(w, r)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/v1"
}

func doctor(t *testing.T, args ...string) (int, string) {
	t.Helper()
	e, out, errOut := env("", false)
	code := run(context.Background(), append([]string{"doctor", "--socket", filepath.Join(t.TempDir(), "yok")}, args...), e)
	return code, out.String() + errOut.String()
}

func gitRepo(t *testing.T) string {
	t.Helper()
	ws := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", ws).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	return ws
}

// Doctor kurulumu yalnızca okur: ne dizin ne veritabanı oluşturur.
func TestDoctorHealthyAndLeavesNothingBehind(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	url := fakeOllama(t, 1<<20, "completion", "tools")
	code, out := doctor(t, "--ollama-url", url, "--workspace", gitRepo(t))
	if code != 0 || !strings.Contains(out, "Her şey hazır") || !strings.Contains(out, "model hazır: qwen3:8b") {
		t.Fatalf("code = %d\n%s", code, out)
	}
	if left, _ := os.ReadDir(home); len(left) != 0 {
		t.Errorf("doctor created %v", left)
	}

	db := filepath.Join(home, ".agentd", "agatha.db")
	st, err := store.Open(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	code, out = doctor(t, "--ollama-url", url, "--workspace", gitRepo(t))
	if code != 0 || !strings.Contains(out, "veritabanı sağlam") || !strings.Contains(out, "veri dizini") {
		t.Fatalf("code = %d\n%s", code, out)
	}
	if left, _ := os.ReadDir(filepath.Dir(db)); len(left) != 1 {
		t.Errorf("files next to the database: %v", left)
	}
}

func TestDoctorFindsProblems(t *testing.T) {
	ok := fakeOllama(t, 1<<20, "tools")
	status := func(code int) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }))
		t.Cleanup(srv.Close)
		return srv.URL + "/v1"
	}
	bad := filepath.Join(t.TempDir(), "bad.json")
	os.WriteFile(bad, []byte("{"), 0o600)
	missing := filepath.Join(t.TempDir(), "mcp.json")
	os.WriteFile(missing, []byte(`{"servers":{"x":{"command":"boyle-bir-program-yok"}}}`), 0o600)
	corrupt := filepath.Join(t.TempDir(), "c.db")
	os.WriteFile(corrupt, []byte(strings.Repeat("bozuk", 1000)), 0o600)

	for name, c := range map[string]struct {
		args []string
		code int
		want string
	}{
		"server down":     {[]string{"--ollama-url", "http://127.0.0.1:1/v1"}, 1, "ollama serve"},
		"wrong key":       {[]string{"--ollama-url", status(401), "--api-key-env", "BENIM_ANAHTARIM"}, 1, "BENIM_ANAHTARIM"},
		"server error":    {[]string{"--ollama-url", status(503)}, 1, "503"},
		"no model list":   {[]string{"--ollama-url", status(404)}, 0, "listelemiyor"},
		"unknown model":   {[]string{"--ollama-url", ok, "--model", "yok:1b"}, 1, "ollama pull yok:1b"},
		"latest tag":      {[]string{"--ollama-url", ok, "--model", "baska"}, 0, "model hazır: baska"},
		"no tool support": {[]string{"--ollama-url", fakeOllama(t, 1<<20, "completion")}, 1, "araç çağıramıyor"},
		"small context":   {[]string{"--ollama-url", fakeOllama(t, 4096, "tools"), "--context-tokens", "8000"}, 0, "OLLAMA_CONTEXT_LENGTH=8000"},
		"strong missing":  {[]string{"--ollama-url", ok, "--strong-model", "yok:70b"}, 1, "yok:70b"},
		"strong flags":    {[]string{"--ollama-url", ok, "--model-tier", "strong"}, 1, "--strong-model"},
		"broken mcp":      {[]string{"--ollama-url", ok, "--mcp-config", bad}, 1, "MCP yapılandırması okunamıyor"},
		"mcp program":     {[]string{"--ollama-url", ok, "--mcp-config", missing}, 0, "boyle-bir-program-yok bulunamadı"},
		"broken nodes":    {[]string{"--ollama-url", ok, "--nodes-config", bad}, 1, "uzak makine yapılandırması"},
		"corrupt db":      {[]string{"--ollama-url", ok, "--db", corrupt}, 1, "veritabanı açılamıyor"},
		"not a repo":      {[]string{"--ollama-url", ok, "--workspace", t.TempDir()}, 0, "git init"},
		"no workspace":    {[]string{"--ollama-url", ok, "--workspace", "/yok/boyle"}, 1, "proje dizini bulunamadı"},
	} {
		t.Run(name, func(t *testing.T) {
			if code, out := doctor(t, c.args...); code != c.code || !strings.Contains(out, c.want) {
				t.Errorf("code = %d, want %d and %q:\n%s", code, c.code, c.want, out)
			}
		})
	}
}

func TestDoctorChecksDataDirPermissions(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".agentd")
	os.Mkdir(dir, 0o700)
	url, ws := fakeOllama(t, 1<<20, "tools"), gitRepo(t)
	for mode, want := range map[os.FileMode]int{0o755: 0, 0o777: 1} {
		os.Chmod(dir, mode)
		if code, out := doctor(t, "--ollama-url", url, "--workspace", ws); code != want || !strings.Contains(out, "chmod 700") {
			t.Errorf("%v: code = %d\n%s", mode, code, out)
		}
	}
}

// Anthropic'e hiçbir istek gitmez; anahtarın kendisi yazılmaz.
func TestDoctorNeverCallsAnthropic(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-gizli")
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("request sent to the paid API") }))
	defer srv.Close()
	code, out := doctor(t, "--ollama-url", fakeOllama(t, 1<<20, "tools"), "--strong-provider", "anthropic", "--strong-model", "claude-x", "--strong-url", srv.URL)
	if code != 0 || !strings.Contains(out, "claude-x") || strings.Contains(out, "gizli") {
		t.Fatalf("code = %d\n%s", code, out)
	}
}
