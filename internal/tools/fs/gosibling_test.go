package fs

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const fiyatGo = "package fiyat\n\nfunc Yardimci(x int) int { return x }\n\nfunc Indirim(fiyat, yuzde int) int {\n\treturn fiyat - yuzde\n}\n\ntype T struct{}\n\nfunc (t *T) Ad() string { return \"\" }\n\ntype (\n\tA int\n)\n"

// Ölçümde model dosya adını işlevin adından uydurdu. Hata yeni dosya açmayı
// önerince de işlevi ikinci bir dosyaya yazdı ve paket derlenmez oldu.
func TestEditPointsToTheFileOfADeclaration(t *testing.T) {
	const fixed = "func Indirim(fiyat, oran int) int {\n\treturn fiyat * (100 - oran) / 100\n}"
	const guess = "func Indirim(fiyat, oran int) int {\n\treturn fiyat - oran\n}"
	const at = `Indirim is in fiyat/fiyat.go at line 5. To change Indirim, edit it where it is: set path to "fiyat/fiyat.go", old_text to the line "func Indirim(fiyat, yuzde int) int {"`
	const twice = `Indirim is already declared in fiyat/fiyat.go at line 5, in the same package`
	const create = "To create a new file, set old_text to an empty string"
	for _, c := range []struct {
		name, path, old, new, err string
		files                     map[string]string
	}{
		{name: "edit of an invented file (real run)", path: "fiyat/indirim.go", old: guess, new: fixed, err: at},
		{name: "the name is only in new_text", path: "fiyat/indirim.go", old: "return fiyat - oran", new: "package fiyat\n\n" + fixed, err: at},
		{name: "unknown function", path: "fiyat/indirim.go", old: "func Yok() {", new: "func Yok2() {", err: create},
		{name: "in two files", path: "fiyat/indirim.go", old: guess, new: fixed, err: create, files: map[string]string{"fiyat/b.go": "package fiyat\n\n" + guess + "\n"}},
		{name: "not a Go file", path: "fiyat/indirim.txt", old: guess, new: fixed, err: create},

		{name: "a second copy in a new file (real run)", path: "fiyat/indirim.go", new: "package fiyat\n\n" + fixed, err: twice},
		{name: "appended to another file", path: "fiyat/b.go", old: "var x = 1", new: "var x = 1\n\n" + fixed, err: twice, files: map[string]string{"fiyat/b.go": "package fiyat\n\nvar x = 1\n"}},
		{name: "in an internal test file", path: "fiyat/a_test.go", new: "package fiyat\n\n" + fixed, err: twice},
		{name: "a method", path: "fiyat/b.go", new: "package fiyat\n\nfunc (x T) Ad() string { return \"\" }", err: "(T).Ad is already declared"},
		{name: "a grouped type", path: "fiyat/b.go", new: "package fiyat\n\ntype A string", err: `set path to "fiyat/fiyat.go". To move it`},

		{name: "in an external test file", path: "fiyat/a_test.go", new: "package fiyat_test\n\n" + fixed},
		{name: "in another directory", path: "baska/a.go", new: "package fiyat\n\n" + fixed},
		{name: "a new function", path: "fiyat/b.go", new: "package fiyat\n\nfunc Zam() {}"},
		{name: "a platform file", path: "fiyat/b_linux.go", new: "package fiyat\n\n" + fixed},
		{name: "a build tag", path: "fiyat/b.go", new: "//go:build !linux\n\npackage fiyat\n\n" + fixed},
		{name: "the other file has a build tag", path: "fiyat/b.go", new: "package fiyat\n\nfunc P() {}", files: map[string]string{"fiyat/p.go": "//go:build !linux\n\npackage fiyat\n\nfunc P() {}\n"}},
		{name: "separate programs", path: "arac/b.go", new: "package main\n\nfunc yaz() {}\n\nfunc main() {}", files: map[string]string{"arac/a.go": "package main\n\nfunc yaz() {}\n\nfunc main() {}\n"}},
		{name: "a helper of a program", path: "arac/b.go", new: "package main\n\nfunc yaz() {}", err: "yaz is already declared in arac/a.go", files: map[string]string{"arac/a.go": "package main\n\nfunc yaz() {}\n\nfunc main() {}\n"}},
		{name: "already declared twice", path: "fiyat/b.go", old: "return 1", new: "return 2", files: map[string]string{"fiyat/b.go": "package fiyat\n\nfunc Indirim() int { return 1 }\n"}},
	} {
		root := t.TempDir()
		write(t, filepath.Join(root, "fiyat", "fiyat.go"), fiyatGo)
		for f, s := range c.files {
			write(t, filepath.Join(root, f), s)
		}
		tool, args := &EditFileTool{Root: root}, editArgsJSON(c.path, c.old, c.new)
		a := tool.Assess(args)
		_, err := tool.Execute(context.Background(), args)
		if (a.Err == nil) != (err == nil) || (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: assess=%v execute=%v", c.name, a.Err, err)
		}
		if got, statErr := os.ReadFile(filepath.Join(root, c.path)); err != nil && string(got) != c.files[c.path] {
			t.Errorf("%s: written anyway: %q %v", c.name, got, statErr)
		}
	}

	// İpucuna uyan düzenleme işlevi yerinde değiştirir.
	root := t.TempDir()
	write(t, filepath.Join(root, "fiyat", "fiyat.go"), fiyatGo)
	if _, err := (&EditFileTool{Root: root}).Execute(context.Background(), editArgsJSON("fiyat/fiyat.go", "func Indirim(fiyat, yuzde int) int {", fixed)); err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(fiyatGo, "func Indirim(fiyat, yuzde int) int {\n\treturn fiyat - yuzde\n}", fixed, 1)
	if got, _ := os.ReadFile(filepath.Join(root, "fiyat", "fiyat.go")); string(got) != want {
		t.Errorf("after the hint: %s", got)
	}
}
