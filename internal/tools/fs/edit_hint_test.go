package fs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Gerçek denemede (qwen3:8b) dosyada tek tab varken model old_text'i iki tabla
// gönderdi, dosyayı yeniden okudu ve aynı hatayı tekrarladı. Girinti
// genişliği farklıysa düzenleme uygulanmaz; hata eşleşen satırı read_file'daki
// gibi (tablar boşluk) gösterir ve dosya değişmez.
func TestEditWhitespaceHint(t *testing.T) {
	const calc = "package calc\n\n// Add iki sayının toplamını döner.\nfunc Add(a, b int) int {\n\treturn a - b\n}\n"
	cases := []struct {
		name    string
		content string
		old     string
		want    []string // hatada geçmesi gerekenler
		notWant []string
	}{
		{name: "extra tab (real run)", content: calc, old: "\t\treturn a - b",
			want: []string{"matches lines 5-5 except for whitespace", `5 | "    return a - b"`}, notWant: []string{`\t`}},
		{name: "two spaces instead of a tab, multi-line", content: calc, old: "func Add(a, b int) int {\n  return a - b\n}",
			want: []string{"matches lines 4-6", `4 | "func Add(a, b int) int {"`, `5 | "    return a - b"`, `6 | "}"`}},
		{name: "CRLF file", content: "a\r\n\tb\r\n", old: "  b",
			want: []string{"matches lines 2-2", `2 | "    b"`}, notWant: []string{`\r`, `\t`}},
		{name: "ambiguous", content: "x\n\tdup()\ny\n\tdup()\n", old: "dup() ",
			want: []string{"matches 2 places"}, notWant: []string{"exact lines"}},
		{name: "really different text", content: calc, old: "\treturn a * b",
			notWant: []string{"except for whitespace", "places"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			file := filepath.Join(root, "calc.go")
			write(t, file, tc.content)
			a := (&EditFileTool{Root: root}).Assess(editArgsJSON("calc.go", tc.old, "\treturn a + b"))
			if a.Err == nil {
				t.Fatal("expected old_text not found")
			}
			msg := a.Err.Error()
			if !strings.HasPrefix(msg, "INVALID_ARGS: old_text not found in calc.go") {
				t.Fatalf("error = %q", msg)
			}
			for _, w := range tc.want {
				if !strings.Contains(msg, w) {
					t.Errorf("error lacks %q:\n%s", w, msg)
				}
			}
			for _, w := range tc.notWant {
				if strings.Contains(msg, w) {
					t.Errorf("error must not contain %q:\n%s", w, msg)
				}
			}
			if got, _ := os.ReadFile(file); string(got) != tc.content {
				t.Fatal("a failed edit must not change the file")
			}
		})
	}
}

// Uzun bloklarda dosya içeriği hataya dökülmez; yalnızca satır aralığı verilir.
func TestEditWhitespaceHintLongBlock(t *testing.T) {
	var file, old strings.Builder
	for i := 0; i < maxHintLines+5; i++ {
		file.WriteString("\tline\n")
		old.WriteString("  line\n") // genişlik 2, dosyada 4: eşleşmez, yalnızca ipucu
	}
	root := t.TempDir()
	write(t, filepath.Join(root, "f.txt"), "start\n"+file.String())
	a := (&EditFileTool{Root: root}).Assess(editArgsJSON("f.txt", old.String(), "x"))
	if a.Err == nil {
		t.Fatal("expected error")
	}
	msg := a.Err.Error()
	if !strings.Contains(msg, "matches lines 2-36") || strings.Contains(msg, `line"`) || len(msg) > 400 {
		t.Fatalf("long-block hint wrong (%d bytes):\n%s", len(msg), msg)
	}
}
