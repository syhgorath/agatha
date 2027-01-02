package plugin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/syhgorath/agatha/internal/security"
	"github.com/syhgorath/agatha/internal/userconf"
)

// write, dir/name altında sh ile çalışan tek araçlı bir eklenti yazar.
func write(t *testing.T, dir, name, tool, script string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(p, 0o700); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(p, ManifestName), `{"name":"`+name+`","tools":[{"name":"t","description":"d","command":["./run.sh"]`+tool+`}]}`, 0o600)
	put(t, filepath.Join(p, "run.sh"), "#!/bin/sh\n"+script, 0o700)
	return p
}

func put(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil { // umask'tan bağımsız
		t.Fatal(err)
	}
}

// one, tek eklentili bir dizinde aracı hazırlar.
func one(t *testing.T, tool, script string, s Settings) *Tool {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, "p", tool, script)
	s.Enabled = true
	if err := Save(dir, "p", &s); err != nil {
		t.Fatal(err)
	}
	tools := Open(dir, "/is/alani", OpenOptions{Getenv: func(k string) (string, bool) {
		v, ok := map[string]string{"PATH": os.Getenv("PATH"), "OPENAI_API_KEY": "gizli", "IZINLI": "evet"}[k]
		return v, ok
	}})
	if len(tools) != 1 {
		t.Fatalf("tools = %d", len(tools))
	}
	return tools[0]
}

func TestToolRunsInItsFolderWithMinimalEnvironment(t *testing.T) {
	tool := one(t, `,"params":{"ad":"Kişi"}`, `cat; echo; basename "$PWD"; echo "$AGENTD_WORKSPACE"; env | cut -d= -f1`, Settings{Env: []string{"IZINLI"}})
	out, err := tool.Execute(context.Background(), `{"ad":"Ayşe $(x) \"y\""}`)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(out, "\n")
	if lines[0] != `{"ad":"Ayşe $(x) \"y\""}` || lines[1] != "p" || lines[2] != "/is/alani" {
		t.Errorf("out = %q", lines[:3])
	}
	if !slices.Contains(lines, "IZINLI") || slices.Contains(lines, "OPENAI_API_KEY") {
		t.Errorf("environment = %q", lines[3:])
	}
}

func TestArgumentsAreCheckedBeforeRunning(t *testing.T) {
	mark := filepath.Join(t.TempDir(), "ran")
	tool := one(t, `,"params":{"ad":"Kişi","adet":{"type":"integer","optional":true},"oran":{"type":"number","optional":true},"ac":{"type":"boolean","optional":true},"renk":{"enum":["mavi","al"],"optional":true}}`,
		"touch "+mark, Settings{})
	for args, want := range map[string]string{
		`{}`:                      `missing required parameter "ad"`,
		`{"ad":5}`:                `"ad" must be of type string`,
		`{"ad":"x","adet":1.5}`:   `"adet" must be of type integer`,
		`{"ad":"x","oran":"1"}`:   `"oran" must be of type number`,
		`{"ad":"x","ac":"true"}`:  `"ac" must be of type boolean`,
		`{"ad":"x","renk":"mor"}`: "must be one of: mavi, al",
		`{"ad":"x","yas":3}`:      `unknown parameter "yas"; parameters: ac, ad, adet, oran, renk`,
		`{"ad":`:                  "must be a JSON object",
	} {
		_, err := tool.Execute(context.Background(), args)
		if err == nil || !strings.Contains(err.Error(), "INVALID_ARGS") || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", args, err, want)
		}
		// Kullanıcıya bozuk bir çağrı sorulmaz.
		if a := tool.Assess(args); a.Err == nil {
			t.Errorf("%s: assessed without error", args)
		}
	}
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("the program ran with invalid arguments")
	}
	if _, err := tool.Execute(context.Background(), `{"ad":"x","adet":2,"oran":1.5,"ac":true,"renk":"al"}`); err != nil {
		t.Fatal(err)
	}
}

func TestFailureReportsOutput(t *testing.T) {
	tool := one(t, "", "echo yarim; echo 'neden bu' >&2; exit 3", Settings{})
	_, err := tool.Execute(context.Background(), "")
	if err == nil || !strings.Contains(err.Error(), "exit status 3") || !strings.Contains(err.Error(), "neden bu") || !strings.Contains(err.Error(), "yarim") {
		t.Fatalf("err = %v", err)
	}
	if out, err := one(t, "", "true", Settings{}).Execute(context.Background(), ""); err != nil || out != "(no output)" {
		t.Fatalf("out = %q, %v", out, err)
	}
}

// Süre dolunca program, başlattığı alt süreçlerle birlikte durur.
func TestTimeoutStopsTheWholeGroup(t *testing.T) {
	mark := filepath.Join(t.TempDir(), "yasiyor")
	tool := one(t, `,"timeout_sec":1`, "(sleep 2; touch "+mark+") & sleep 20", Settings{})
	start := time.Now()
	_, err := tool.Execute(context.Background(), "")
	if err == nil || !strings.Contains(err.Error(), "did not finish within 1s") {
		t.Fatalf("err = %v", err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("took %s", d)
	}
	time.Sleep(time.Until(start.Add(3 * time.Second)))
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("a child process survived the timeout")
	}
}

// Program bitip arkada bir süreç bırakırsa çağrı takılmaz, süreç de kalmaz.
func TestLeftoverProcessIsStopped(t *testing.T) {
	mark := filepath.Join(t.TempDir(), "yasiyor")
	tool := one(t, "", "(sleep 3; touch "+mark+") & echo tamam", Settings{})
	start := time.Now()
	out, err := tool.Execute(context.Background(), "")
	if err != nil || out != "tamam" {
		t.Fatalf("out = %q, %v", out, err)
	}
	time.Sleep(time.Until(start.Add(4 * time.Second)))
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("a background process survived the call")
	}
}

func TestEndlessOutputIsCut(t *testing.T) {
	tool := one(t, "", "head -c 3000000 /dev/zero | tr '\\0' a", Settings{})
	out, err := tool.Execute(context.Background(), "")
	if err != nil || len(out) > maxOutputBytes+100 || !strings.HasSuffix(out, "[output cut at 1 MiB]") {
		t.Fatalf("len = %d, err = %v", len(out), err)
	}
}

func TestPermissionsComeFromTheUser(t *testing.T) {
	a := one(t, "", "true", Settings{}).Assess("{}")
	if a.Decision != security.PolicyRequiresApproval || !strings.HasPrefix(a.Summary, "plugin:p:t ") || !strings.Contains(a.Detail, "./run.sh") {
		t.Errorf("assessment = %+v", a)
	}
	if a := one(t, "", "true", Settings{Allow: []string{"t"}}).Assess("{}"); a.Decision != security.PolicyAllowed {
		t.Errorf("allowed tool: %+v", a)
	}
}

func TestOpenSelectsTools(t *testing.T) {
	dir, ws := t.TempDir(), t.TempDir()
	for _, n := range []string{"acik", "izinli", "kapali", "yeni", "baska", "bozuk"} {
		write(t, dir, n, "", "true")
	}
	put(t, filepath.Join(dir, "bozuk", ManifestName), "{", 0o600)
	for n, s := range map[string]Settings{"acik": {Enabled: true, Workspaces: []string{ws}}, "izinli": {Enabled: true, Allow: []string{"t"}},
		"kapali": {}, "baska": {Enabled: true, Workspaces: []string{t.TempDir()}}, "bozuk": {Enabled: true}} {
		if err := Save(dir, n, &s); err != nil {
			t.Fatal(err)
		}
	}
	names := func(o OpenOptions) (out []string) {
		for _, tool := range Open(dir, ws, o) {
			out = append(out, tool.Definition().Function.Name)
		}
		return out
	}
	if got := names(OpenOptions{}); !slices.Equal(got, []string{"plugin__acik__t", "plugin__izinli__t"}) {
		t.Errorf("tools = %q", got)
	}
	if got := names(OpenOptions{ReadOnly: true}); !slices.Equal(got, []string{"plugin__izinli__t"}) {
		t.Errorf("read-only tools = %q", got)
	}
	if Open("", ws, OpenOptions{}) != nil || Open(filepath.Join(dir, "yok"), ws, OpenOptions{}) != nil {
		t.Error("missing directory returned tools")
	}
}

func TestInsecureOrLinkedPluginIsNotUsed(t *testing.T) {
	for name, spoil := range map[string]func(dir, p string){
		"folder":   func(_, p string) { os.Chmod(p, 0o777) },
		"manifest": func(_, p string) { os.Chmod(filepath.Join(p, ManifestName), 0o666) },
		"program":  func(_, p string) { os.Chmod(filepath.Join(p, "run.sh"), 0o777) },
		"parent":   func(dir, _ string) { os.Chmod(dir, 0o777) },
		"state":    func(dir, _ string) { os.Chmod(filepath.Join(dir, stateName), 0o666) },
		"link": func(dir, p string) {
			real := filepath.Join(filepath.Dir(dir), "gercek")
			os.Rename(p, real)
			os.Symlink(real, p)
		},
		"renamed": func(dir, p string) {
			put(t, filepath.Join(p, ManifestName), `{"name":"baska","tools":[{"name":"t","description":"d","command":["true"]}]}`, 0o600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "plugins")
			p := write(t, dir, "p", "", "true")
			if err := Save(dir, "p", &Settings{Enabled: true}); err != nil {
				t.Fatal(err)
			}
			if len(Open(dir, "/", OpenOptions{})) != 1 {
				t.Fatal("plugin should be usable before")
			}
			spoil(dir, p)
			if got := Open(dir, "/", OpenOptions{}); len(got) != 0 {
				t.Errorf("%d tools opened", len(got))
			}
		})
	}
}

func TestManifestErrors(t *testing.T) {
	tool := func(s string) string {
		return `{"name":"p","tools":[{"name":"t","description":"d","command":["true"]` + s + `}]}`
	}
	for body, want := range map[string]string{
		`{"name":"hava_durumu","tools":[]}`:                                                                      "geçersiz ad",
		`{"name":"p","tools":[]}`:                                                                                "araç içermeli",
		`{"name":"p","allow":["t"],"tools":[]}`:                                                                  "unknown field",
		`{"name":"p","env":["A=b"],"tools":[]}`:                                                                  "değişken adı",
		`{"name":"p","tools":[{"name":"t","command":["true"]}]}`:                                                 "description gerekli",
		`{"name":"p","tools":[{"name":"t","description":"d"}]}`:                                                  "command gerekli",
		`{"name":"p","tools":[{"name":"çay","description":"d","command":["true"]}]}`:                             "Türkçe harf",
		`{"name":"p","tools":[{"name":"t","description":"d","command":["../x"]}]}`:                               "dışına çıkıyor",
		`{"name":"p","tools":[{"name":"t","description":"d","command":["run.sh"]}]}`:                             `./run.sh`,
		`{"name":"p","tools":[{"name":"` + strings.Repeat("a", 60) + `","description":"d","command":["true"]}]}`: "çok uzun",
		tool(`,"timeout_sec":601`):                                                                               "timeout_sec",
		tool(`,"params":{"şehir":"x"}`):                                                                          "geçersiz parametre adı",
		tool(`,"params":{"a":{"type":"list"}}`):                                                                  "geçersiz type",
		tool(`,"params":{"a":{"zorunlu":true}}`):                                                                 "unknown field",
		tool(`,"params":{"a":{"type":"integer","enum":["1"]}}`):                                                  "enum",
		`{"name":"p","tools":[{"name":"t","description":"d","command":["true"]},{"name":"t","description":"d","command":["true"]}]}`: "iki kez",
	} {
		dir := t.TempDir()
		put(t, filepath.Join(dir, ManifestName), body, 0o600)
		put(t, filepath.Join(dir, "run.sh"), "", 0o700)
		if _, err := ReadManifest(dir); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s:\n err = %v, want %q", body, err, want)
		}
	}
}

func TestStageAndCommit(t *testing.T) {
	dir, src := filepath.Join(t.TempDir(), "plugins"), t.TempDir()
	p := write(t, src, "p", "", "echo bir")
	os.Mkdir(filepath.Join(p, ".git"), 0o700)
	put(t, filepath.Join(p, ".git", "config"), "x", 0o600)
	os.Chmod(filepath.Join(p, "run.sh"), 0o777)

	install := func(s Settings) {
		t.Helper()
		st, err := Stage(dir, p)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Discard()
		if got, _ := Load(dir); slices.ContainsFunc(got, func(p *Plugin) bool { return strings.HasPrefix(p.Name, ".") }) {
			t.Fatal("staged copy is listed")
		}
		if err := st.Commit(s); err != nil {
			t.Fatal(err)
		}
	}
	run := func() string {
		t.Helper()
		tools := Open(dir, "/", OpenOptions{})
		if len(tools) != 1 {
			t.Fatalf("%d tools", len(tools))
		}
		out, err := tools[0].Execute(context.Background(), "")
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	install(Settings{Enabled: true})
	if got := run(); got != "bir" {
		t.Errorf("out = %q", got)
	}
	// Kaynağı sonradan değiştirmek kurulu kopyayı değiştirmez.
	put(t, filepath.Join(p, "run.sh"), "#!/bin/sh\necho iki", 0o700)
	if got := run(); got != "bir" {
		t.Errorf("installed copy followed the source: %q", got)
	}
	install(Settings{Enabled: true})
	if got := run(); got != "iki" {
		t.Errorf("after update: %q", got)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 { // p, plugins.json
		t.Errorf("leftovers: %v", entries)
	}
	if _, err := os.Stat(filepath.Join(dir, "p", ".git")); err == nil {
		t.Error(".git copied")
	}

	os.Symlink("/etc/hosts", filepath.Join(p, "bag"))
	if _, err := Stage(dir, p); err == nil || !strings.Contains(err.Error(), "sembolik bağ") {
		t.Errorf("symlink: %v", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 2 {
		t.Errorf("failed stage left files: %v", entries)
	}
	if err := Remove(dir, "p"); err != nil {
		t.Fatal(err)
	}
	if st, _ := loadState(dir); len(st.Plugins) != 0 {
		t.Errorf("settings left: %v", st.Plugins)
	}
}

func TestSummaryCannotBeForged(t *testing.T) {
	m := Manifest{Name: "p", Description: "x\x1b[2J\n  araç iyi: zararsız\u202e", Tools: []ToolSpec{{Name: "t", Description: "d\r\ne", Command: []string{"sh", "-c", "a\nb"}}}}
	s := m.Summary()
	if strings.ContainsAny(s, "\x1b\r\u202e") || strings.Count(s, "\n") != 2 {
		t.Errorf("summary = %q", s)
	}
}

func TestCheckModeNamesTheFix(t *testing.T) {
	dir := t.TempDir()
	os.Chmod(dir, 0o777)
	if err := userconf.CheckMode(dir); !errors.Is(err, userconf.ErrInsecure) || !strings.Contains(err.Error(), "chmod 700") {
		t.Errorf("err = %v", err)
	}
}
