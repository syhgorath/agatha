package fs

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func appendArgsJSON(path, old, text string) string {
	b, _ := json.Marshal(map[string]any{"path": path, "old_text": old, "new_text": text, "append": true})
	return string(b)
}

func TestEditAppend(t *testing.T) {
	const program = "package main\n\nfunc main() {\n\tx()\n}\n"
	const fn = "func Ekle() {\n    y()\n}"
	const added = "\nfunc Ekle() {\n\ty()\n}\n"
	for _, c := range []struct{ name, file, content, old, text, want, err string }{
		{name: "function gets a blank line and tabs", content: program, text: fn, want: program + added},
		{name: "text with its own spacing", content: program, text: "\n" + fn + "\n\n", want: program + added},
		{name: "two leading blank lines (real run)", content: program, text: "\n\n" + fn, want: program + added},
		{name: "leading and existing blank lines", content: program + "\n", text: "\n" + fn, want: program + added},
		{name: "indented as a whole (real run)", content: program, text: "    func Ekle() {\n        y()\n\n        z()\n    }", want: program + "\nfunc Ekle() {\n\ty()\n\n\tz()\n}\n"},
		{name: "indented with tabs", content: program, text: "\tfunc Ekle() {\n\t\ty()\n\t}", want: program + added},
		{name: "commented function", content: program, text: "// Ekle ekler.\n" + fn, want: program + "\n// Ekle ekler." + added},
		{name: "blank line is already there", content: program + "\n", text: fn, want: program + added},
		{name: "no line break at the end", content: strings.TrimSuffix(program, "\n"), text: fn, want: program + added},
		{name: "plain lines stay together", file: ".gitignore", content: "bin\n", text: "dist", want: "bin\ndist\n"},
		{name: "indented function of a class", file: "a.py", content: "class A:\n    x = 1\n", text: "    def f(self):\n        pass", want: "class A:\n    x = 1\n    def f(self):\n        pass\n"},
		{name: "CRLF", file: "a.txt", content: "a\r\nb\r\n", text: "c\nd", want: "a\r\nb\r\nc\r\nd\r\n"},
		{name: "empty file is filled", content: "", text: fn, want: strings.TrimPrefix(strings.TrimSuffix(added, "\n"), "\n")},
		{name: "same function again", content: program + added + "\nfunc Son() {}\n", text: fn, err: "already contains this text at line 7"},
		{name: "same function again, at the top", content: "func Ekle() {\n\ty()\n}\n\nfunc Son() {}\n", text: "\n" + fn, err: "already contains this text at line 1"},
		{name: "two blocks", content: program, text: "var a = 1\n\nfunc B() {}", want: program + "\nvar a = 1\n\nfunc B() {}\n"},
		{name: "blank file", file: "a.txt", content: "\n", text: "dist", want: "\ndist\n"},
		{name: "same last line again", file: "a.txt", content: "bin\ndist\n\n", text: "dist", err: "already contains"},
		{name: "a line that is elsewhere may repeat", file: "a.txt", content: "dist\nbin\n", text: "dist", want: "dist\nbin\ndist\n"},
		{name: "with old_text", content: program, old: "}", text: "}\n\n" + fn, err: "old_text must be an empty string"},
		{name: "whole Go file (real run)", content: program, text: "package main\n\n" + fn, err: "new_text is a whole file"},
		{name: "package line in another language", file: "a.txt", content: "a\n", text: "package main", want: "a\npackage main\n"},
		{name: "empty Go file takes a whole file", content: "", text: "package main\n", want: "package main\n"},
		{name: "old_text only names the place (real run)", content: program, old: "}\n", text: fn, want: program + added},
		{name: "inexact last lines as old_text (real run)", content: program, old: "x()\n}\n", text: fn, want: program + added},
		{name: "old_text is a declaration", content: program, old: "func main() {", text: fn, err: "old_text must be an empty string"},
		{name: "old_text is repeated in new_text", content: program, old: "    x()", text: "func Ekle() {\n    x()\n}", err: "old_text must be an empty string"},
		{name: "old_text without a new declaration", content: program, old: "x()", text: "z()", err: "old_text must be an empty string"},
		{name: "function that is already there (real run)", content: program, text: "func main() {\n    z()\n}", err: "already declares"},
		{name: "same words in another language", file: "a.txt", content: "func a\n", text: "func a\nb", want: "func a\n\nfunc a\nb\n"},
		{name: "only blanks", content: program, text: "\n \n", err: "nothing to append"},
	} {
		root := t.TempDir()
		if c.file == "" {
			c.file = "a.go"
		}
		if c.err != "" {
			c.want = c.content
		}
		file := filepath.Join(root, c.file)
		write(t, file, c.content)
		tool, args := &EditFileTool{Root: root}, appendArgsJSON(c.file, c.old, c.text)
		a := tool.Assess(args)
		_, err := tool.Execute(context.Background(), args)
		if (a.Err == nil) != (c.err == "") || (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: assess=%v execute=%v", c.name, a.Err, err)
		}
		if err == nil && c.content != "" && !strings.HasPrefix(a.Summary, "edit_file sonuna ekle "+c.file+" (+") {
			t.Errorf("%s: summary = %q", c.name, a.Summary)
		}
		if got, _ := os.ReadFile(file); string(got) != c.want {
			t.Errorf("%s: content = %q, want %q", c.name, got, c.want)
		}
	}

	// Olmayan dosya oluşturulur; yol yine jail içinde kalır.
	root := t.TempDir()
	tool := &EditFileTool{Root: root}
	if _, err := tool.Execute(context.Background(), appendArgsJSON("yeni/a.txt", "", "a")); err != nil {
		t.Error(err)
	}
	if a := tool.Assess(appendArgsJSON("../a.txt", "", "a")); a.Err == nil {
		t.Error("append left the workspace")
	}
}

// Gerçek denemede qwen3:8b ve qwen3:14b dosyanın sonuna fonksiyon eklemek için
// old_text'e yalnızca "}" yazdı ve "occurs 5 times" hatasını tekrar tekrar aldı.
func TestEditErrorSuggestsAppend(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "a.go"), "f(1)\n\tx()\n}\nf(2)\n\tx()\n}\n")
	tool := &EditFileTool{Root: root}
	for _, c := range []struct {
		old, new string
		want     bool
	}{
		{"}", "}\n\nfunc Ekle() {}", true},
		{"    x()\n}", "    x()\n}\n\nfunc Ekle() {}", true},
		{"", "func Ekle() {}", true},
		{"}", "]", false},
		{"", "package main\n\nfunc Ekle() {}", false},
	} {
		a := tool.Assess(editArgsJSON("a.go", c.old, c.new))
		if a.Err == nil || strings.Contains(a.Err.Error(), "set append to true") != c.want {
			t.Errorf("%q: err = %v", c.old, a.Err)
		}
		if whole := strings.HasPrefix(c.new, "package "); strings.Contains(a.Err.Error(), "new_text is a whole file") != whole {
			t.Errorf("%q: whole file = %t, err = %v", c.old, whole, a.Err)
		}
	}
}
