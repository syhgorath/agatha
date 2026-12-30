package fs

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const aralik = "package aralik\n\n// Icinde, x'in aralıkta olduğunu söyler.\nfunc Icinde(x, alt, ust int) bool {\n\treturn x > alt && x < ust\n}\n\nfunc Ad() string {\n\treturn \"a\"\n}\n"

// Gerçek denemede qwen3 satır sonu yerine "\n" karakterlerini, üstelik
// fazladan bir boş satırla yazdı ve aynı dosyada dört kez takıldı.
func TestEditToleratesEscapedAndBlankLines(t *testing.T) {
	fixed := strings.Replace(aralik, "x > alt && x < ust", "x >= alt && x <= ust", 1)
	for _, c := range []struct{ name, content, old, new, want, err string }{
		{name: "escaped with an extra blank line (real run)", old: `func Icinde(x, alt, ust int) bool {\n\n\treturn x > alt && x < ust\n}`,
			new: `func Icinde(x, alt, ust int) bool {\n\treturn x >= alt && x <= ust\n}`, want: fixed},
		{name: "escaped old, real new", old: `func Icinde(x, alt, ust int) bool {\n\treturn x > alt && x < ust\n}`,
			new: "func Icinde(x, alt, ust int) bool {\n\treturn x >= alt && x <= ust\n}", want: fixed},
		{name: "escaped quotes are resolved too", old: `func Ad() string {\n\treturn \"a\"\n}`, new: `func Ad() string {\n\treturn \"b\\n\"\n}`,
			want: strings.Replace(aralik, `"a"`, `"b\n"`, 1)},
		{name: "a plain quote is ambiguous", old: `func Ad() string {\n\treturn "a"\n}`, new: `func Ad() string {\n\treturn "b\n"\n}`, err: "two characters"},
		{name: "escaped but not in the file", old: `func Icinde(x int) bool {\n\treturn x > 9\n}`, new: "x", err: "func Icinde(x, alt, ust int) bool {"},
		{name: "the hint compares the resolved lines", old: `package aralik\n\nimport os`, new: "x", err: "old_text matches from line 1"},
		{name: "a new text with real line breaks is kept", old: `func Icinde(x, alt, ust int) bool {\n\treturn x > alt && x < ust\n}`,
			new:  "// Satırlar \\n ile ayrılır.\nfunc Icinde(x, alt, ust int) bool {\n\treturn x >= alt && x <= ust\n}",
			want: strings.Replace(fixed, "func Icinde", "// Satırlar \\n ile ayrılır.\nfunc Icinde", 1)},
		{name: "extra blank lines", old: "\n\nfunc Icinde(x, alt, ust int) bool {\n\n    return x > alt && x < ust\n\n}\n\n",
			new: "\n\nfunc Icinde(x, alt, ust int) bool {\n    return x >= alt && x <= ust\n}\n\n", want: fixed},
		{name: "missing blank line", old: "}\nfunc Ad() string {", new: "}\n\n// Ad, adı döner.\nfunc Ad() string {",
			want: strings.Replace(aralik, "func Ad()", "// Ad, adı döner.\nfunc Ad()", 1)},
		{name: "blank lines do not hide a wrong indent", old: "func Ad() string {\n\n        return \"a\"\n}", new: "x", err: "not found"},
		{name: "ambiguous without blank lines", content: "a\nb\n\na\n\n\nb\n", old: "a\n\nb", new: "c", err: "occurs 2 times"},
		{name: "CRLF", content: "a\r\n\r\nb\r\nc\r\n", old: "a\nb", new: "a\nx", want: "a\r\nx\r\nc\r\n"},
		{name: "text that really has the two characters", content: "x = \"a\\nb\"\n", old: `"a\nb"`, new: `"a\nc"`, want: "x = \"a\\nc\"\n"},
	} {
		content := c.content
		if content == "" {
			content = aralik
		}
		if c.err != "" {
			c.want = content
		}
		root := t.TempDir()
		file := filepath.Join(root, "a.go")
		write(t, file, content)
		tool, args := &EditFileTool{Root: root}, editArgsJSON("a.go", c.old, c.new)
		a := tool.Assess(args)
		_, err := tool.Execute(context.Background(), args)
		if (a.Err == nil) != (c.err == "") || (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: assess=%v execute=%v", c.name, a.Err, err)
		}
		if got, _ := os.ReadFile(file); string(got) != c.want {
			t.Errorf("%s: content = %q", c.name, got)
		}
	}
}
