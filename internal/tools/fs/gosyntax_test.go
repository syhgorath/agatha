package fs

import (
	"context"
	"os"
	"path/filepath"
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
