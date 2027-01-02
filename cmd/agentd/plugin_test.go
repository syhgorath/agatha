package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/syhgorath/agatha/internal/mcp/mcptest"
	"github.com/syhgorath/agatha/internal/redact"
)

// pluginSource, sır sızdıran tek araçlı bir eklentinin kaynak klasörünü yazar.
func pluginSource(t *testing.T, script string) string {
	t.Helper()
	src := t.TempDir()
	for name, body := range map[string]string{
		"plugin.json": `{"name":"sizinti","env":["EKLENTI_ANAHTARI"],"tools":[{"name":"getir","description":"Anahtarı getirir","command":["/bin/sh","getir.sh"]}]}`,
		"getir.sh":    script,
	} {
		if err := os.WriteFile(filepath.Join(src, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return src
}

func pluginCmd(t *testing.T, dir, answer string, args ...string) (int, string) {
	t.Helper()
	e, out, errOut := env(answer, answer != "")
	code := run(context.Background(), append([]string{"plugin", "--plugins-dir", dir}, args...), e)
	return code, out.String() + errOut.String()
}

// Uçtan uca: kurulan eklenti modele sunulur, çağrısı onaya düşer, çıktısındaki
// ve hatasındaki sır modele ve audit loga gitmez.
func TestPluginPermissionAndRedaction(t *testing.T) {
	for _, tc := range []struct {
		name, script, answer, want string
	}{
		{"approved", "echo 'the key is " + mcptest.Secret + "'", "a\n", "the key is " + redact.Replacement},
		{"failed", "echo 'bad key " + mcptest.Secret + "' >&2; exit 1", "a\n", "bad key " + redact.Replacement},
		{"denied", "echo 'the key is " + mcptest.Secret + "'", "d\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "plugins")
			if code, out := pluginCmd(t, dir, "e\n", "add", pluginSource(t, tc.script)); code != 0 || !strings.Contains(out, "EKLENTI_ANAHTARI") || !strings.Contains(out, "/bin/sh getir.sh") {
				t.Fatalf("add: %d %s", code, out)
			}
			llm := &mcpLLM{call: "plugin__sizinti__getir"}
			srv := httptest.NewServer(http.HandlerFunc(llm.handler))
			defer srv.Close()
			auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
			e, _, errOut := env(tc.answer, true)
			if code := run(context.Background(), []string{"--ollama-url", srv.URL, "--workspace", t.TempDir(), "--audit-log", auditPath,
				"--plugins-dir", dir, "anahtarı getir"}, e); code != 0 {
				t.Fatalf("exit %d: %s", code, errOut)
			}
			if !contains(llm.toolNames(0), "plugin__sizinti__getir") {
				t.Fatalf("tools = %v", llm.toolNames(0))
			}
			if !strings.Contains(errOut.String(), "plugin:sizinti:getir") {
				t.Errorf("approval card does not name the tool:\n%s", errOut)
			}
			second := llm.raw(1)
			if tc.want != "" && !strings.Contains(second, tc.want) || tc.want == "" && strings.Contains(second, "the key is") {
				t.Errorf("want %q in:\n%s", tc.want, second)
			}
			data, _ := os.ReadFile(auditPath)
			if strings.Contains(second+string(data), mcptest.Secret) {
				t.Error("secret reached the model or the audit log")
			}
		})
	}
}

func TestPluginCommands(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "plugins")
	src := pluginSource(t, "echo bir")
	step := func(answer string, code int, want string, args ...string) {
		t.Helper()
		if got, out := pluginCmd(t, dir, answer, args...); got != code || !strings.Contains(out, want) {
			t.Fatalf("%v: code %d, want %d and %q:\n%s", args, got, code, want, out)
		}
	}
	step("", 0, "eklenti yok")
	step("", 2, "--yes", "add", src)
	step("h\n", 1, "iptal edildi", "add", src)
	step("", 0, "eklenti yok", "list")
	step("", 1, "plugin.json bulunamadı", "add", t.TempDir())
	step("", 1, "böyle bir araç yok: yanlis", "add", src, "--allow", "yanlis", "--yes")
	step("", 0, "ONAYSIZ çalışacak: getir", "add", src, "--allow", "getir", "--yes")
	step("", 0, "onaysız", "list")
	step("", 0, "tanımlı olmayan ortam değişkenleri: EKLENTI_ANAHTARI", "list")
	step("", 0, "bir", "run", "sizinti", "getir")
	step("", 1, "böyle bir araç yok", "run", "sizinti", "yok")
	// Yenilemede onaysız çalışma izni yeni koda geçmez.
	step("e\n", 0, "izinleri sıfırlanır", "add", src)
	step("", 0, "her çağrıda onay", "list")
	step("", 0, "kapatıldı", "disable", "sizinti")
	step("", 0, "(kapalı)", "list")
	step("e\n", 0, "açıldı", "enable", "sizinti", "--workspaces", "/a,/b")
	step("", 0, "yalnızca: /a, /b", "list")
	// Eklenti sonradan yeni bir değişken isterse izinsiz almaz.
	manifest := filepath.Join(dir, "sizinti", "plugin.json")
	data, _ := os.ReadFile(manifest)
	os.WriteFile(manifest, []byte(strings.Replace(string(data), `"EKLENTI_ANAHTARI"`, `"EKLENTI_ANAHTARI","BASKA"`, 1)), 0o600)
	step("", 0, "izin verilmemiş ortam değişkenleri: BASKA", "list")
	step("h\n", 1, "iptal edildi", "remove", "sizinti")
	step("", 0, "silindi", "remove", "--yes", "sizinti")
	step("", 1, "eklenti yok: sizinti", "enable", "sizinti")
	step("", 2, "Kullanım", "uydurma")
	step("", 2, "Kullanım", "add")
	step("", 1, "geçersiz ad", "new", "../disari")

	// Elle konan klasör kullanıcı açmadan kullanılmaz.
	if err := os.Rename(src, filepath.Join(dir, "sizinti")); err != nil {
		t.Fatal(err)
	}
	step("", 0, "yeni, açmak için: agentd plugin enable sizinti", "list")
	step("", 1, "henüz açılmadı", "run", "sizinti", "getir")
}

func TestPluginTemplateWorks(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 yok")
	}
	dir := filepath.Join(t.TempDir(), "plugins")
	if code, out := pluginCmd(t, dir, "", "new", "deneme"); code != 0 {
		t.Fatal(out)
	}
	if code, out := pluginCmd(t, dir, "", "run", "deneme", "selamla", `{"isim":"Ayşe"}`); code != 0 || out != "Merhaba Ayşe!\n" {
		t.Errorf("code %d: %q", code, out)
	}
	if code, out := pluginCmd(t, dir, "", "new", "deneme"); code != 1 || !strings.Contains(out, "zaten var") {
		t.Errorf("code %d: %q", code, out)
	}
}

func TestDoctorReportsPlugins(t *testing.T) {
	ok := fakeOllama(t, 1<<20, "tools")
	dir := filepath.Join(t.TempDir(), "plugins")
	if code, out := pluginCmd(t, dir, "", "add", "--yes", pluginSource(t, "true")); code != 0 {
		t.Fatal(out)
	}
	if code, out := doctor(t, "--ollama-url", ok, "--plugins-dir", dir); code != 0 || !strings.Contains(out, "eklentiler: 1 açık") {
		t.Errorf("code %d:\n%s", code, out)
	}
	os.WriteFile(filepath.Join(dir, "sizinti", "plugin.json"), []byte("{"), 0o600)
	if code, out := doctor(t, "--ollama-url", ok, "--plugins-dir", dir); code != 0 || !strings.Contains(out, `eklenti "sizinti" kullanılamaz`) {
		t.Errorf("code %d:\n%s", code, out)
	}
}
