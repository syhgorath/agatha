package fs

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

const wholeOld = "package main\n\nimport \"testing\"\n\nfunc TestEkle(t *testing.T) {\n\tif Ekle(1) != 1 {\n\t\tt.Error(\"x\")\n\t}\n}\n\nfunc yardim() {}\n"

// Gerçek denemede qwen3:8b old_text'e yalnızca "package main" yazıp new_text'te
// dosyanın tamamını gönderdi; eski içerik altında kaldı ve dosya her denemede
// biraz daha katlandı.
func TestEditRefusesAWholeFileInPlaceOfAPart(t *testing.T) {
	long := "package main\n\nvar x = 1\n" + strings.Repeat("// satır\n", maxHintLines+1) + "\nfunc a() {}\n"
	whole := strings.ReplaceAll(strings.Replace(wholeOld, "!= 1", "!= 2", 1), "\t", "    ")
	for _, c := range []struct{ name, content, old, new, want, err string }{
		{name: "package line only (real run)", old: "package main", new: whole, err: `6 | "    if Ekle(1) != 1 {"`},
		{name: "empty old_text", old: "", new: whole, err: `6 | "    if Ekle(1) != 1 {"`},
		{name: "lines are only added", old: "package main", new: strings.Replace(wholeOld, "func yardim", "func yeni() {}\n\nfunc yardim", 1), err: "only lines 8-10 of it change"},
		{name: "added at the top", content: "func a() {}\n", old: "", new: "package main\n\nfunc a() {}", err: `1 | "func a() {}"`},
		{name: "changed line is not unique", content: "package main\n\nfunc a() {\n\tx()\n}\n\nfunc b() {\n\tx()\n}\n", old: "package main",
			new: "package main\n\nfunc a() {\n\tx()\n}\n\nfunc b() {\n\ty()\n}\n", err: "only lines 7-8 of it change"},
		{name: "CRLF", content: "package main\r\n\r\nfunc a() {}\r\n", old: "package main", new: "package main\n\nfunc a() { x() }", err: "only lines 3-3 of it change"},
		{name: "too much changes", content: long, old: "package main", new: strings.ReplaceAll(long, "satır", "line"), err: "in smaller parts"},
		{name: "method again", content: "package main\n\nfunc (a A) f() {}\n", old: "package main", new: "package main\n\nfunc (a A) f() { x() }", err: "only lines 3-3"},
		{name: "same method name on another type", content: "package main\n\nfunc (a A) f() {}\n", old: "package main", new: "package main\n\nfunc (b B) f() {}",
			want: "package main\n\nfunc (b B) f() {}\n\nfunc (a A) f() {}\n"},
		{name: "second init", content: "package main\n\nfunc init() {}\n", old: "package main", new: "package main\n\nfunc init() {}",
			want: "package main\n\nfunc init() {}\n\nfunc init() {}\n"},
		{name: "whole file with a syntax error", old: "package main", new: strings.Replace(whole, "{}", "{", 1), err: "Do not send the whole file again"},
		{name: "same line with tabs and with spaces", content: "package main\n\nfunc a() {\n    x()\n}\n\nfunc b() {\n\tx()\n}\n", old: "package main",
			new: "package main\n\nfunc a() {\n    x()\n}\n\nfunc b() {\n    y()\n}\n", err: "only lines 7-8 of it change"},
		{name: "a part repeats a declaration", old: "func yardim() {}", new: "func yardim() {}\n\nfunc TestEkle() {}", err: "line 13: TestEkle is declared twice"},
		{name: "a line may be replaced by a new declaration", old: "import \"testing\"", new: "func yeni() {}", want: strings.Replace(wholeOld, "import \"testing\"", "func yeni() {}", 1)},
		{name: "blank file is filled", content: "\n", old: "", new: "package main\n", want: "package main\n"},
		{name: "nothing differs", old: "package main", new: "\n" + wholeOld, err: "already has exactly this content"},
		{name: "the whole file as old_text", old: wholeOld, new: whole, want: strings.Replace(wholeOld, "!= 1", "!= 2", 1)},
		{name: "only the head of the file", old: "package main\n\nimport \"testing\"", new: "package main\n\nimport (\n    \"fmt\"\n    \"testing\"\n)",
			want: strings.Replace(wholeOld, "import \"testing\"", "import (\n\t\"fmt\"\n\t\"testing\"\n)", 1)},
		{name: "head with a new function", old: "package main\n\nimport \"testing\"", new: "package main\n\nimport \"testing\"\n\nfunc yeni() {}",
			want: strings.Replace(wholeOld, "import \"testing\"", "import \"testing\"\n\nfunc yeni() {}", 1)},
	} {
		if c.content == "" {
			c.content = wholeOld
		}
		root := t.TempDir()
		file := filepath.Join(root, "a_test.go")
		write(t, file, c.content)
		if c.err != "" {
			c.want = c.content
		}
		tool, args := &EditFileTool{Root: root}, editArgsJSON("a_test.go", c.old, c.new)
		a := tool.Assess(args)
		_, err := tool.Execute(context.Background(), args)
		if (a.Err == nil) != (c.err == "") || (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: assess=%v execute=%v", c.name, a.Err, err)
		}
		if err != nil { // gösterilen satırlar old_text olarak tek yere uymalıdır
			var shown []string
			for _, m := range regexp.MustCompile(`(?m)^ *\d+ \| (".*")$`).FindAllStringSubmatch(err.Error(), -1) {
				l, _ := strconv.Unquote(m[1])
				shown = append(shown, l)
			}
			if len(shown) > 0 {
				if a := tool.Assess(editArgsJSON("a_test.go", strings.Join(shown, "\n"), "yeni")); a.Err != nil && !strings.Contains(a.Err.Error(), "would not compile") {
					t.Errorf("%s: the shown lines do not work as old_text: %v", c.name, a.Err)
				}
			}
		}
		if got, _ := os.ReadFile(file); string(got) != c.want {
			t.Errorf("%s: content = %q", c.name, got)
		}
	}
}

func TestEditAppendsAWholeFileToABlankOne(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "a.go"), "\n")
	if a := (&EditFileTool{Root: root}).Assess(appendArgsJSON("a.go", "", "package main")); a.Err != nil {
		t.Error(a.Err)
	}
}

// Bir dizginin içindeki "package" satırı metni bütün bir dosya yapmaz.
func TestEditAppendAllowsPackageLineInsideAString(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "a_test.go"), wholeOld)
	tool := &EditFileTool{Root: root}
	if a := tool.Assess(appendArgsJSON("a_test.go", "", "const kaynak = `\npackage x\n`")); a.Err != nil {
		t.Error(a.Err)
	}
}

// Ölçümde qwen3:8b yeni test dosyasını package satırı olmadan oluşturdu.
func TestEditNewGoFileNeedsAPackageLine(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "a_test.go"), "package notlar_test\n")
	write(t, filepath.Join(root, "b.go"), "package notlar\n")
	write(t, filepath.Join(root, "bozuk.go"), "func\n")
	write(t, filepath.Join(root, "test", "a_test.go"), "package x_test\n")
	write(t, filepath.Join(root, "bos", "a.txt"), "package y\n")
	mustSymlink(t, filepath.Join(root, "b.go"), filepath.Join(root, "bos", "b.go"))
	tool := &EditFileTool{Root: root}
	const fn = "func TestEkle(t *testing.T) {}"
	for _, c := range []struct{ path, text, err string }{
		{"yeni_test.go", fn, `start it with "package notlar", the package`},
		{"test/yeni.go", fn, `start it with "package x", the package`},
		{"bos/yeni.go", fn, "start it with a package line"},
		{"yok/yeni.go", fn, "start it with a package line"},
		{"yeni.go", "// Belge.\n\npackage notlar\n\nfunc a() {", ""},
		{"yeni.txt", fn, ""},
	} {
		for _, args := range []string{editArgsJSON(c.path, "", c.text), appendArgsJSON(c.path, "", c.text)} {
			err := tool.Assess(args).Err
			if (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
				t.Errorf("%s: err = %v", c.path, err)
			}
			if c.err == "" {
				continue
			}
			if _, err := tool.Execute(context.Background(), args); err == nil {
				t.Errorf("%s was created", c.path)
			}
		}
	}
}
