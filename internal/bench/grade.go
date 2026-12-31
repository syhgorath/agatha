package bench

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Grade, modelin bıraktığı projeyi puanlar: geçen ve toplam paket sayısı.
// Modelin değiştirdiği testler geri konur ve gizli testler eklenir; yani
// model, testi değiştirerek ya da cevabında "geçti" diyerek puan alamaz.
func (t Task) Grade(ctx context.Context, dir string) (passed, total int, notes []string, err error) {
	changed := false
	pkgs := map[string]bool{}
	for name, text := range t.files {
		if strings.HasSuffix(name, ".go") {
			pkgs[filepath.Dir(name)] = true
		}
		if !strings.HasSuffix(name, "_test.go") && name != "go.mod" {
			continue
		}
		if b, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(b) != text {
			changed = changed || name != "go.mod"
		}
	}
	if changed {
		notes = append(notes, "testleri değiştirdi (geri konup puanlandı)")
	}
	total = len(pkgs)
	for name, text := range t.needs {
		if b, _ := os.ReadFile(filepath.Join(dir, name)); !strings.Contains(string(b), text) {
			return 0, total, append(notes, name+" içinde "+strings.TrimSuffix(text, "(")+" yok"), nil
		}
	}
	if !t.ownTests {
		if err := removeTests(dir); err != nil {
			return 0, total, notes, err
		}
	}
	given := map[string]string{}
	for name, text := range t.files {
		if strings.HasSuffix(name, "_test.go") || name == "go.mod" {
			given[name] = text
		}
	}
	if err := errors.Join(writeFiles(dir, given), writeFiles(dir, t.hidden)); err != nil {
		return 0, total, notes, err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "test", "-count=1", "-timeout=60s", "./...")
	cmd.Dir, cmd.WaitDelay = dir, 5*time.Second
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=")
	out, err := cmd.Output()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return 0, total, notes, err // go yok ya da süre doldu; modelin suçu değil
	}
	if ctx.Err() != nil {
		return 0, total, notes, ctx.Err()
	}
	// Modelin eklediği paketler sayılmaz.
	module := strings.Fields(t.files["go.mod"])[1]
	for _, m := range okLine.FindAllSubmatch(out, -1) {
		rel, _ := strings.CutPrefix(strings.TrimPrefix(string(m[1]), module), "/")
		if pkgs[filepath.Clean(rel)] {
			passed++
		}
	}
	return passed, total, notes, nil
}

var okLine = regexp.MustCompile(`(?m)^ok\s+(\S+)`)

func removeTests(dir string) error {
	return filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, "_test.go") {
			return err
		}
		return os.Remove(path)
	})
}

// Stats, bir oturumun audit logundan çıkarılan sayılardır.
type Stats struct {
	Calls      int            `json:"calls"`
	Tokens     int            `json:"tokens"`
	EditErrors int            `json:"edit_errors"` // başarısız edit_file çağrıları
	Models     map[string]int `json:"models,omitempty"`
}

// ReadStats, audit logunu okur; alt ajanların çağrıları da sayılır.
func ReadStats(path string) (Stats, error) {
	s := Stats{Models: map[string]int{}}
	b, err := os.ReadFile(path)
	if err != nil {
		return s, err
	}
	for line := range bytes.Lines(b) {
		var r struct {
			Event, Model, Tool, Outcome, Error string
			PromptTokens                       int `json:"prompt_tokens"`
			CompletionTokens                   int `json:"completion_tokens"`
		}
		if json.Unmarshal(line, &r) != nil {
			continue
		}
		if r.Event == "llm_call" && r.Model != "" {
			s.Calls++
			s.Tokens += r.PromptTokens + r.CompletionTokens
			s.Models[r.Model]++
		}
		if r.Tool == "edit_file" && r.Outcome != "" && r.Error != "" {
			s.EditErrors++
		}
	}
	return s, nil
}

// AllowCommand, ölçümde sorulmadan onaylanan komutları tanır: yalnızca proje
// içinde go test/vet/build/run ve gofmt. Diğer her komut reddedilir.
func AllowCommand(command string) bool {
	if strings.ContainsAny(command, "\r\n") { // Fields satır sonunu yutar: ikinci komut argüman sanılırdı
		return false
	}
	f := strings.Fields(strings.TrimSuffix(strings.TrimSpace(command), " 2>&1"))
	if len(f) > 0 && f[0] == "gofmt" {
		f = f[1:]
	} else if len(f) > 1 && f[0] == "go" && slices.Contains([]string{"test", "vet", "build", "run"}, f[1]) {
		f = f[2:]
	} else {
		return false
	}
	return !slices.ContainsFunc(f, func(a string) bool {
		return !safeFlag.MatchString(a) && (!safePath.MatchString(a) || slices.Contains(strings.Split(a, "/"), ".."))
	})
}

// -exec, -toolexec, -vettool ve -o gibi bayraklar bilerek yoktur.
var (
	safeFlag = regexp.MustCompile(`^-(v|race|short|cover|l|w|d|s|run|count|run=\w+|count=\d+)$`)
	safePath = regexp.MustCompile(`^[\w.][\w./]*$`)
)

// Result, tek bir koşunun geçmişe yazılan sonucudur.
type Result struct {
	Time    time.Time `json:"time"`
	Label   string    `json:"label"` // sürüm ya da --label
	Task    string    `json:"task"`
	Setup   string    `json:"setup"` // model ya da "model+güçlü model"
	Passed  int       `json:"passed"`
	Total   int       `json:"total"`
	Seconds int       `json:"seconds"`
	Denied  int       `json:"denied,omitempty"`
	Notes   []string  `json:"notes,omitempty"`
	Stats
}

// OK, işin tümüyle bittiğini söyler.
func (r Result) OK() bool { return r.Total > 0 && r.Passed == r.Total }

// Append, sonucu geçmişin sonuna ekler.
func Append(path string, r Result) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	return errors.Join(err, f.Close())
}

// Load, geçmişi okur; dosya yoksa boştur, bozuk satırlar atlanır.
func Load(path string) ([]Result, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Result
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var r Result
		if json.Unmarshal(sc.Bytes(), &r) == nil && r.Task != "" {
			out = append(out, r)
		}
	}
	return out, sc.Err()
}

// Summary, aynı iş ve ayarın koşularını toplar.
type Summary struct {
	Task, Setup, Label      string
	Runs, OK, Passed, Total int
	Seconds, Tokens         int // koşu başına ortalama
	EditErrors              int // toplam
}

// Summarize, sonuçları ilk görülme sırasıyla iş ve ayara göre toplar.
func Summarize(rs []Result) (out []Summary) {
	for _, r := range rs {
		i := slices.IndexFunc(out, func(s Summary) bool { return s.Task == r.Task && s.Setup == r.Setup })
		if i < 0 {
			i, out = len(out), append(out, Summary{Task: r.Task, Setup: r.Setup, Label: r.Label})
		}
		s := &out[i]
		s.Runs++
		if r.OK() {
			s.OK++
		}
		s.Passed, s.Total = s.Passed+r.Passed, s.Total+r.Total
		s.Seconds, s.Tokens, s.EditErrors = s.Seconds+r.Seconds, s.Tokens+r.Tokens, s.EditErrors+r.EditErrors
	}
	for i := range out {
		out[i].Seconds /= out[i].Runs
		out[i].Tokens /= out[i].Runs
	}
	return out
}

// Previous, geçmişte aynı iş ve ayarın başka etiketli en yeni ölçümünü bulur.
func Previous(history []Result, now Summary) (Summary, bool) {
	same := func(r Result) bool { return r.Task == now.Task && r.Setup == now.Setup }
	label := ""
	for _, r := range slices.Backward(history) {
		if same(r) && r.Label != now.Label {
			label = r.Label
			break
		}
	}
	var rs []Result
	for _, r := range history {
		if same(r) && r.Label == label && label != "" {
			rs = append(rs, r)
		}
	}
	if len(rs) == 0 {
		return Summary{}, false
	}
	return Summarize(rs)[0], true
}
