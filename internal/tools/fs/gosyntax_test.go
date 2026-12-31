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

// Gerçek denemede görülen dosya: hata iletisindeki tırnaklar kaçırılmamış.
const badGo = "package deneme\n\nimport \"testing\"\n\nfunc TestTers(t *testing.T) {\n\tif got := Ters(\"\"); got != \"\" {\n\t\tt.Errorf(\"Ters(\"\") = %q\", got)\n\t}\n}\n"

func TestEditReportsGoSyntaxErrors(t *testing.T) {
	root := t.TempDir()
	tool := &EditFileTool{Root: root}
	args := editArgsJSON("a_test.go", "", badGo)
	if a := tool.Assess(args); a.Err != nil || !strings.Contains(a.Detail, "⚠ Bu haliyle derlenmez: line 7: ") {
		t.Fatalf("the card does not warn: %v %q", a.Err, a.Detail)
	}
	out, err := tool.Execute(context.Background(), args)
	if err != nil || !strings.Contains(out, "a_test.go was written, but it is not valid Go") || !strings.Contains(out, `t.Errorf("Ters("") = %q", got)`) {
		t.Fatalf("out=%q err=%v", out, err)
	}
	if got, _ := os.ReadFile(filepath.Join(root, "a_test.go")); string(got) != badGo {
		t.Fatal("the file must still be written: an edit in several steps may be broken in between")
	}
	// Yalnızca hatalı satır düzelince uyarı kalkar.
	out, err = tool.Execute(context.Background(), editArgsJSON("a_test.go", `"Ters("") = %q"`, `"Ters(\"\") = %q"`))
	if err != nil || strings.Contains(out, "NOTE") {
		t.Fatalf("out=%q err=%v", out, err)
	}
}

func TestSyntaxErrors(t *testing.T) {
	if got := syntaxErrors("a.txt", badGo); got != nil {
		t.Errorf("not a Go file: %v", got)
	}
	if got := syntaxErrors("A.GO", "package a\nfunc {"); len(got) == 0 {
		t.Error("extension case")
	}
	if got := syntaxErrors("a.go", ""); len(got) != 1 { // boş dosya: satır sınırları
		t.Errorf("empty file: %v", got)
	}
	many := "package a\n" + strings.Repeat("func f( {\n}\n", 20)
	if got := syntaxErrors("a.go", many); len(got) != maxSyntaxErrors {
		t.Errorf("%d errors", len(got))
	}
	long := "package a\nvar s = \"" + strings.Repeat("ş", 500) + "\n"
	if got := syntaxErrors("a.go", long); len(got) == 0 || len([]rune(got[0])) > 260 {
		t.Errorf("long line: %q", got)
	}
}

const goodGo = `package fiyat

// Yardimci, girdiyi kaydirir.
func Yardimci(x int) int {
	return x + 1
}

// Indirim, yuzde indirim uygular.
func Indirim(fiyat, yuzde int) int {
	return fiyat - yuzde
}

type T struct{}

func (t *T) Ad() string { return "" }
`

// Ölçümde qwen3:14b yalnızca return satırını old_text olarak verip new_text'e
// bütün işlevi yazdı. Dosyada func satırı ikilendi, model onu onaramadı.
func TestEditRefusesToBreakAGoFile(t *testing.T) {
	const fixed = "func Indirim(fiyat, yuzde int) int {\n\treturn fiyat - fiyat*yuzde/100\n}"
	const sub = "new_text replaces exactly the lines of old_text"
	const whole = "Send all of these lines"
	for _, c := range []struct{ name, file, old, new, err string }{
		{"the whole function for one line (real run)", "a.go", "    return fiyat - yuzde", fixed, whole},
		{"the whole function for its head", "a.go", "func Indirim(fiyat, yuzde int) int {", fixed, whole},
		{"with its comment", "a.go", "    return fiyat - yuzde", "// Indirim, yuzde indirim uygular.\n" + fixed, whole},
		{"a second copy that parses", "a.go", "type T struct{}", "type T struct{}\n\n" + fixed, "Indirim already exists at lines 9-11. Leave it out"},
		{"the function for an unrelated line", "a.go", "    return x + 1", fixed, "Indirim already exists at lines 9-11. Leave it out"},
		{"the function after another one", "a.go", "    return fiyat - yuzde", "type U int\n\n" + fixed, "Indirim already exists at lines 9-11. Leave it out"},
		{"a second method", "a.go", "type T struct{}", "type T struct{}\n\nfunc (x T) Ad() string { return \"a\" }", "(T).Ad is declared twice"},
		{"a second type", "a.go", "type T struct{}", "type T struct{}\n\ntype (\n\tA int\n\tT int\n)", "T is declared twice"},
		{"a lost brace", "a.go", "    return fiyat - yuzde\n}", "    return fiyat", sub},
		{"a function broken as a whole", "a.go", "func Indirim(fiyat, yuzde int) int {\n    return fiyat - yuzde\n}", "func Indirim(fiyat, yuzde int) int {\n    return fiyat", sub},
		{"the right edit", "a.go", "    return fiyat - yuzde", "    return fiyat - fiyat*yuzde/100", ""},
		{"a function in place of itself", "a.go", "func Indirim(fiyat, yuzde int) int {\n    return fiyat - yuzde\n}", fixed, ""},
		{"a new function", "a.go", "type T struct{}", "type T struct{}\n\nfunc Ad() string { return \"\" }", ""},
		{"repeatable names", "a.go", "type T struct{}", "type T struct{}\n\nfunc init() {}\n\nfunc init() {}\n\nfunc _() {}\n\nfunc _() {}", ""},
		{"another language", "a.txt", "    return fiyat - yuzde", fixed, ""},
	} {
		root := t.TempDir()
		file := filepath.Join(root, c.file)
		write(t, file, goodGo)
		tool, args := &EditFileTool{Root: root}, editArgsJSON(c.file, c.old, c.new)
		a := tool.Assess(args)
		_, err := tool.Execute(context.Background(), args)
		if (a.Err == nil) != (err == nil) || (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: assess=%v execute=%v", c.name, a.Err, err)
			continue
		}
		if err == nil {
			continue
		}
		if got, _ := os.ReadFile(file); string(got) != goodGo {
			t.Errorf("%s: the file changed", c.name)
		}
		if c.err != whole {
			continue
		}
		// İpucuna uyan ikinci deneme işlevi yerinde değiştirir.
		var shown []string
		for _, m := range regexp.MustCompile(`(?m)^ *\d+ \| (".*")$`).FindAllStringSubmatch(err.Error(), -1) {
			l, _ := strconv.Unquote(m[1])
			shown = append(shown, l)
		}
		if _, err := tool.Execute(context.Background(), editArgsJSON(c.file, strings.Join(shown, "\n"), c.new)); err != nil {
			t.Errorf("%s: following the hint: %v", c.name, err)
		}
		want := strings.Replace(goodGo, "fiyat - yuzde", "fiyat - fiyat*yuzde/100", 1)
		if got, _ := os.ReadFile(file); string(got) != want {
			t.Errorf("%s: after the hint: %s", c.name, got)
		}
	}
}

// Zaten derlenmeyen bir dosya adım adım onarılabilir.
func TestBrokenGoFileCanStillBeEdited(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "a.go"), "package a\n\nfunc f() {\nfunc g( {\n}\n")
	tool := &EditFileTool{Root: root}
	if _, err := tool.Execute(context.Background(), editArgsJSON("a.go", "func f() {", "func f() {}")); err != nil {
		t.Fatal(err)
	}
	// Yinelenen tanımı olan dosyada başka bir yer de düzeltilebilir.
	write(t, filepath.Join(root, "b.go"), "package a\n\nfunc f() {}\n\nfunc f() {}\n\nvar x = 1\n")
	if _, err := tool.Execute(context.Background(), editArgsJSON("b.go", "var x = 1", "var x = 2")); err != nil {
		t.Fatal(err)
	}
}

// Uzun bir işlevin satırları gösterilmez; model yalnızca değişeni göndermeli.
func TestLongDeclarationIsNotQuoted(t *testing.T) {
	root := t.TempDir()
	body := strings.Repeat("\tx++\n", maxHintLines) + "\treturn 1\n}"
	write(t, filepath.Join(root, "a.go"), "package a\n\nvar x int\n\nfunc F() int {\n"+body+"\n")
	a := (&EditFileTool{Root: root}).Assess(editArgsJSON("a.go", "\treturn 1", "func F() int {\n"+body))
	if a.Err == nil || !strings.Contains(a.Err.Error(), "Send only the lines that change") || strings.Contains(a.Err.Error(), " | ") {
		t.Fatalf("err = %v", a.Err)
	}
}
