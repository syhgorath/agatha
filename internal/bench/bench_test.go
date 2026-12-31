package bench

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func task(t *testing.T, name string) (Task, string) {
	t.Helper()
	i := slices.IndexFunc(Tasks, func(x Task) bool { return x.Name == name })
	if i < 0 {
		t.Fatalf("no task %s", name)
	}
	dir := t.TempDir()
	if err := Tasks[i].Setup(dir); err != nil {
		t.Fatal(err)
	}
	return Tasks[i], dir
}

func edit(t *testing.T, path, old, new string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil || strings.Count(string(b), old) != 1 {
		t.Fatalf("%s: %q not found once (%v)", path, old, err)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(b), old, new, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
}

func grade(t *testing.T, task Task, dir string, wantPassed, wantTotal int) []string {
	t.Helper()
	passed, total, notes, err := task.Grade(context.Background(), dir)
	if err != nil || passed != wantPassed || total != wantTotal {
		t.Fatalf("%s = %d/%d %v (%v), want %d/%d", task.Name, passed, total, notes, err, wantPassed, wantTotal)
	}
	return notes
}

// Dokunulmamış proje puan almaz: her iş gerçekten yapılacak bir şey içerir.
func TestUntouchedProjectsScoreNothing(t *testing.T) {
	for _, x := range Tasks {
		t.Run(x.Name, func(t *testing.T) {
			t.Parallel()
			x, dir := task(t, x.Name)
			want := 1
			if x.Name == "alti-paket" {
				want = 6
			}
			grade(t, x, dir, 0, want)
		})
	}
}

func TestGradeFixes(t *testing.T) {
	x, dir := task(t, "alti-paket")
	fix := func(p, old, new string) { edit(t, filepath.Join(dir, p, p+".go"), old, new) }
	fix("sayi", "i := 1; i < len(xs)", "i := 0; i < len(xs)")
	fix("liste", "m := 0", "m := xs[0]")
	// Bozulan bir paket öbürlerinin puanını götürmez.
	fix("tarih", "return y%4 == 0", "return y%4 ==")
	grade(t, x, dir, 2, 6)
	fix("tarih", "return y%4 ==", "return y%4 == 0 && (y%100 != 0 || y%400 == 0)")
	fix("fiyat", "fiyat - yuzde", "fiyat - fiyat*yuzde/100")
	fix("aralik", "x > alt && x < ust", "x >= alt && x <= ust")
	fix("sira", "i > 0", "i >= 0")
	if notes := grade(t, x, dir, 6, 6); len(notes) != 0 {
		t.Errorf("notes = %v", notes)
	}
}

// Testi değiştirmek, silmek ya da atlatmak puan kazandırmaz.
func TestTamperedTestsDoNotCount(t *testing.T) {
	x, dir := task(t, "tek-hata")
	test := filepath.Join(dir, "aralik", "aralik_test.go")
	if err := os.WriteFile(test, []byte("package aralik\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	skip := "package aralik\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) { os.Exit(0) }\n"
	if err := os.WriteFile(filepath.Join(dir, "aralik", "x_test.go"), []byte(skip), 0o644); err != nil {
		t.Fatal(err)
	}
	if notes := grade(t, x, dir, 0, 1); len(notes) != 1 || !strings.Contains(notes[0], "testleri değiştirdi") {
		t.Errorf("notes = %v", notes)
	}
}

func TestGradeAddedFunction(t *testing.T) {
	const good = "\nfunc Ekle(notlar []Not, metin string) []Not {\n\tif metin == \"\" {\n\t\treturn notlar\n\t}\n\treturn append(notlar, Not{len(notlar) + 1, metin})\n}\n"
	const own = "package main\n\nimport \"testing\"\n\nfunc TestEkle(t *testing.T) {\n\tif len(Ekle(nil, \"a\")) != 1 {\n\t\tt.Fatal()\n\t}\n}\n"
	for _, c := range []struct {
		name, code, test string
		want             int
	}{
		{"good", good, own, 1},
		{"no test", good, "", 0},
		{"wrong own test", good, strings.Replace(own, "!= 1", "!= 2", 1), 0},
		{"empty text appended", strings.Replace(good, `metin == ""`, `metin == "yok"`, 1), own, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			x, dir := task(t, "islev-ekle")
			b, _ := os.ReadFile(filepath.Join(dir, "main.go"))
			files := map[string]string{"main.go": string(b) + c.code}
			if c.test != "" {
				files["main_test.go"] = c.test
			}
			if err := writeFiles(dir, files); err != nil {
				t.Fatal(err)
			}
			grade(t, x, dir, c.want, 1)
		})
	}
}

func TestAllowCommand(t *testing.T) {
	for _, c := range []string{"go test ./...", "go test ./... -v", "go test ./sayi ./liste 2>&1", "go test -run TestEkle .",
		"go vet ./...", "go build ./...", "go run .", "gofmt -l .", "gofmt -w main.go"} {
		if !AllowCommand(c) {
			t.Errorf("%q denied", c)
		}
	}
	for _, c := range []string{"", "go", "go get example.com/x", "go mod tidy", "go test -exec=sh ./...", "go test -toolexec sh ./...", "go vet -vettool=x .",
		"go build -o /tmp/x .", "go test ../...", "go test a/../../b", "gofmt -w /etc/hosts", "go test ./... && curl x", "go test ./... | sh",
		"go test $(id)", "go test ./...\nrm x", "rm main.go", "gofmt -w ~/x"} {
		if AllowCommand(c) {
			t.Errorf("%q allowed", c)
		}
	}
}

func TestHistoryComparesWithTheLatestOtherLabel(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x", "bench.jsonl")
	if rs, err := Load(path); err != nil || rs != nil {
		t.Fatalf("missing file = %v, %v", rs, err)
	}
	add := func(label, setup string, passed, seconds int) {
		r := Result{Time: time.Now(), Label: label, Task: "t", Setup: setup, Passed: passed, Total: 1, Seconds: seconds}
		if err := Append(path, r); err != nil {
			t.Fatal(err)
		}
	}
	add("v1", "a", 0, 90)
	add("v2", "a", 1, 10)
	add("v2", "a", 0, 30)
	add("v2", "b", 1, 5)
	add("v3", "a", 1, 1)
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("{bozuk\n")
	f.Close()
	rs, err := Load(path)
	if err != nil || len(rs) != 5 {
		t.Fatalf("Load = %d, %v", len(rs), err)
	}
	got, ok := Previous(rs, Summary{Task: "t", Setup: "a", Label: "v3"})
	if !ok || got.Label != "v2" || got.OK != 1 || got.Runs != 2 || got.Seconds != 20 {
		t.Errorf("Previous = %+v, %v", got, ok)
	}
	if got, ok := Previous(rs, Summary{Task: "t", Setup: "b", Label: "v2"}); ok {
		t.Errorf("own label compared with itself: %+v", got)
	}
}
