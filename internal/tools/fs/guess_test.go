package fs

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const siraGo = "package sira\n\nfunc Once() {}\n\n// Tersten, ters cevirir.\nfunc Tersten(xs []int) []int {\n\tout := make([]int, 0, len(xs))\n\tfor i := len(xs) - 1; i > 0; i-- {\n\t\tout = append(out, xs[i])\n\t}\n\treturn out\n}\n\nfunc (a A) Ad() int { return 1 }\n\nfunc Sonra() {}\n"

// Ölçümde qwen3:14b işlevin doğru yeni halini, eski halinin de ilk satırını
// doğru gönderdi, gövdeyi ise okumadan tahmin etti. Hata her seferinde "copy
// the exact text" dedi; model kopyalayamadı ve iş yarıda kaldı.
func TestEditReplacesAFunctionWithAGuessedBody(t *testing.T) {
	const head = "func Tersten(xs []int) []int {\n"
	const guess = head + "\tsonuc := make([]int, 0, len(xs))\n\tfor i := len(xs) - 1; i > 0; i-- {\n\t\tsonuc = append(sonuc, xs[i])\n\t}\n\treturn sonuc\n}\n"
	const fixed = head + "\tsonuc := make([]int, len(xs))\n\tfor i := range xs {\n\t\tsonuc[len(xs)-1-i] = xs[i]\n\t}\n\treturn sonuc\n}\n"
	real := siraGo[strings.Index(siraGo, head):strings.Index(siraGo, "\nfunc (a A)")]
	const no = "old_text not found"
	long := head + strings.Repeat("\t_ = xs\n", maxHintLines-3)
	for _, c := range []struct{ name, file, content, old, new, want, err string }{
		{name: "guessed body (real run)", old: guess, new: fixed, want: strings.Replace(siraGo, real, fixed, 1)},
		{name: "new_text brings a comment", old: guess, new: "// Tersten, yeni.\n" + fixed, want: strings.Replace(siraGo, "// Tersten, ters cevirir.\n"+real, "// Tersten, yeni.\n"+fixed, 1)},
		{name: "a method", content: "package a\n\nfunc (a A) Ad() int {\n\treturn 1\n}\n", old: "func (a A) Ad() int {\n\treturn 0\n}", new: "func (a A) Ad() int {\n\treturn 2\n}", want: "package a\n\nfunc (a A) Ad() int {\n\treturn 2\n}\n"},
		// old_text doğru ama sonundaki boş satır new_text'te yok; sonraki tanım aynı satıra yapışırdı.
		{name: "a lost blank line", old: "func (a A) Ad() int { return 1 }\n\n", new: "func (a A) Ad() int { return 2 }", want: strings.Replace(siraGo, "return 1", "return 2", 1)},
		{name: "a new signature", old: guess, new: strings.Replace(fixed, "xs []int)", "xs ...int)", 1), want: strings.Replace(siraGo, real, strings.Replace(fixed, "xs []int)", "xs ...int)", 1), 1)},
		{name: "exactly at the limit", content: "package sira\n\n" + long + "\treturn nil\n}\n", old: guess, new: fixed, want: "package sira\n\n" + fixed},
		{name: "too long to replace unseen", content: "package sira\n\n" + long + "\t_ = 1\n\treturn nil\n}\n", old: guess, new: fixed, err: no},
		{name: "the first line is guessed too", old: strings.Replace(guess, "xs []int", "ys []int", 1), new: fixed, err: no},
		{name: "another function", old: guess, new: strings.Replace(fixed, "Tersten", "Baska", 1), err: no},
		{name: "two functions", old: guess, new: fixed + "\nfunc Yeni() {}\n", err: no},
		{name: "only a part of it", old: "\tsonuc := make([]int, 0, len(xs))", new: fixed, err: no},
		{name: "a repeated edit", content: strings.Replace(siraGo, real, fixed, 1), old: guess, new: fixed, err: "Tersten in a.go is already exactly like new_text"},
		{name: "a repeated edit with other indentation", content: strings.Replace(siraGo, real, fixed, 1), old: guess, new: strings.ReplaceAll(fixed, "\t", "    "), err: "is already exactly like new_text"},
		{name: "CRLF", content: strings.ReplaceAll(siraGo, "\n", "\r\n"), old: guess, new: fixed, err: no},
		{name: "not Go", file: "a.txt", old: guess, new: fixed, err: no},
	} {
		if c.content == "" {
			c.content = siraGo
		}
		if c.file == "" {
			c.file = "a.go"
		}
		root := t.TempDir()
		file := filepath.Join(root, c.file)
		write(t, file, c.content)
		if c.err != "" {
			c.want = c.content
		}
		tool, args := &EditFileTool{Root: root}, editArgsJSON(c.file, c.old, c.new)
		a := tool.Assess(args)
		out, err := tool.Execute(context.Background(), args)
		if (a.Err == nil) != (err == nil) || (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: assess=%v execute=%v", c.name, a.Err, err)
		}
		if got, _ := os.ReadFile(file); strings.TrimRight(string(got), "\n") != strings.TrimRight(c.want, "\n") {
			t.Errorf("%s: %s", c.name, got)
		}
		if c.name == "guessed body (real run)" {
			// Model silinen gerçek satırları, kullanıcı gerçek farkı görür.
			wantAll(t, out, "the whole of Tersten was replaced", `7 | "    out := make([]int, 0, len(xs))"`, `12 | "}"`)
			wantAll(t, a.Detail, "- \tout := make([]int, 0, len(xs))", "+ \tsonuc := make([]int, len(xs))")
		}
	}
}
