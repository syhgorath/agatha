package fs

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/syhgorath/agatha/internal/security"
)

const goCalc = "package calc\n\n// Add iki sayının toplamını döner.\nfunc Add(a, b int) int {\n\treturn a - b\n}\n"

// applyEdit, düzenlemeyi Assess + Execute ile uygular; dosyanın son halini ve kartı döner.
func applyEdit(t *testing.T, name, content, oldText, newText string) (string, security.Assessment) {
	t.Helper()
	root := t.TempDir()
	file := filepath.Join(root, name)
	write(t, file, content)
	tool := &EditFileTool{Root: root}
	args := editArgsJSON(name, oldText, newText)
	a := tool.Assess(args)
	if a.Err != nil {
		t.Fatalf("assess: %v", a.Err)
	}
	if got, _ := os.ReadFile(file); string(got) != content {
		t.Fatal("Assess must not modify the file")
	}
	if _, err := tool.Execute(context.Background(), args); err != nil {
		t.Fatalf("execute: %v", err)
	}
	got, _ := os.ReadFile(file)
	return string(got), a
}

// Gerçek denemenin kök nedeni: model read_file'da gördüğü tabı edit_file
// argümanına çıplak tab olarak yazıyor, Ollama çağrıyı atıyordu. Artık model
// tabı hiç görmüyor ve boşlukla yazıyor; düzenleme dosyanın tablarıyla uygulanır.
func TestEditSpacesMapToFileTabs(t *testing.T) {
	cases := []struct {
		name, file, content, old, new, want string
		detail                              []string
	}{
		{name: "single line (real run)", file: "calc.go", content: goCalc,
			old: "    return a - b", new: "    return a + b",
			want:   strings.Replace(goCalc, "\treturn a - b", "\treturn a + b", 1),
			detail: []string{"- \treturn a - b", "+ \treturn a + b"}},
		{name: "multi-line, nested, trailing newline", file: "calc.go", content: goCalc,
			old:  "func Add(a, b int) int {\n    return a - b\n}\n",
			new:  "func Add(a, b int) int {\n    if a == 0 {\n        return b\n    }\n    return a + b\n}\n",
			want: "package calc\n\n// Add iki sayının toplamını döner.\nfunc Add(a, b int) int {\n\tif a == 0 {\n\t\treturn b\n\t}\n\treturn a + b\n}\n"},
		{name: "exact old, new lines reindented", file: "calc.go", content: goCalc,
			old: "return a - b", new: "return a + b // düzeltildi\n    // ikinci satır",
			want: strings.Replace(goCalc, "\treturn a - b", "\treturn a + b // düzeltildi\n\t// ikinci satır", 1)},
		{name: "space-indented file stays spaces", file: "app.py", content: "def add(a, b):\n    return a - b\n",
			old: "    return a - b", new: "    if a:\n        return a + b\n    return b",
			want: "def add(a, b):\n    if a:\n        return a + b\n    return b\n"},
		{name: "CRLF preserved", file: "w.go", content: "func f() {\r\n\tx()\r\n}\r\n",
			old: "    x()", new: "    y()\n    z()",
			want: "func f() {\r\n\ty()\r\n\tz()\r\n}\r\n"},
		{name: "deletion", file: "calc.go", content: "func f() {\n\ta()\n\tb()\n}\n",
			old: "    a()\n", new: "",
			want: "func f() {\n\tb()\n}\n"},
		{name: "mid-line start: leading spaces of the first line are not indentation", file: "calc.go", content: "func f() {\n\tfoo(1)\n}\n",
			old: "(1)", new: "    (2)\n    bar()",
			want: "func f() {\n\tfoo    (2)\n\tbar()\n}\n"},
		{name: "whitespace-only lines keep their width", file: "calc.go", content: "func f() {\n\ta()\n}\n",
			old: "    a()", new: "    a()\n    \n    b()",
			want: "func f() {\n\ta()\n\t\n\tb()\n}\n"},
		{name: "alignment spaces after tabs keep their width", file: "calc.go", content: "func f() {\n\tx := 1\n}\n",
			old: "    x := 1", new: "    x := 1\n      // devam",
			want: "func f() {\n\tx := 1\n\t  // devam\n}\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, a := applyEdit(t, tc.file, tc.content, tc.old, tc.new)
			if got != tc.want {
				t.Fatalf("file =\n%q\nwant\n%q", got, tc.want)
			}
			for _, d := range tc.detail {
				if !strings.Contains(a.Detail, d) {
					t.Errorf("approval card lacks %q (must show what is written):\n%s", d, a.Detail)
				}
			}
		})
	}
}

// Girinti genişliği farklıysa (ör. 8 boşluk = iki düzey, dosyada bir düzey)
// eşleşme sayılmaz: tahminle yanlış satır düzenlenmemeli.
func TestEditIndentWidthMustMatch(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "calc.go"), goCalc)
	a := (&EditFileTool{Root: root}).Assess(editArgsJSON("calc.go", "        return a - b", "        return a + b"))
	if a.Err == nil || !strings.Contains(a.Err.Error(), "old_text not found") {
		t.Fatalf("err = %v", a.Err)
	}
}

func TestEditIndentedMatchMustBeUnique(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "f.go"), "func a() {\n\tx()\n}\nfunc b() {\n\tx()\n}\n")
	a := (&EditFileTool{Root: root}).Assess(editArgsJSON("f.go", "    x()", "    y()"))
	if a.Err == nil || !strings.Contains(a.Err.Error(), "occurs 2 times") {
		t.Fatalf("err = %v", a.Err)
	}
}

// read_file baştaki tabları gösterilen genişlikte boşlukla verir ve bunu
// söyler; satır içi tablar korunur. Gösterilen satırlar aynen old_text olarak
// kullanılabilmeli (gidiş-dönüş).
func TestReadFileShowsTabsAsSpacesRoundTrip(t *testing.T) {
	root := t.TempDir()
	content := "package calc\n\nfunc Add(a, b int) int {\n\tif a > 0 {\n\t\treturn a - b\n\t}\n\treturn 0\t// hizalı\n}\n"
	write(t, filepath.Join(root, "calc.go"), content)
	out, err := (&ReadFileTool{Root: root}).Execute(context.Background(), `{"path":"calc.go"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "   5 |         return a - b\n") || !strings.Contains(out, "0\t// hizalı") {
		t.Fatalf("read_file output:\n%s", out)
	}
	if !strings.Contains(out, "tablar 4 boşluk olarak gösterildi") {
		t.Fatalf("no note about expanded tabs:\n%s", out)
	}
	re := regexp.MustCompile(`(?m)^ *\d+ \| (.*)$`)
	var shown []string
	for _, m := range re.FindAllStringSubmatch(out, -1) {
		if strings.HasPrefix(m[1], "\t") || strings.HasPrefix(m[1], " \t") {
			t.Fatalf("leading tab leaked to the model: %q", m[1])
		}
		shown = append(shown, m[1])
	}
	old := strings.Join(shown[3:6], "\n") // 4-6. satırlar, modelin gördüğü haliyle
	got, _ := applyEdit(t, "calc.go", content, old, strings.Replace(old, "a - b", "a + b", 1))
	if got != strings.Replace(content, "a - b", "a + b", 1) {
		t.Fatalf("round trip changed more than the edit:\n%q", got)
	}
}

// Tabsız dosyada read_file not düşmez (gereksiz talimat yok).
func TestReadFileNoNoteWithoutTabs(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "a.py"), "def f():\n    return 1\n")
	out, err := (&ReadFileTool{Root: root}).Execute(context.Background(), `{"path":"a.py"}`)
	if err != nil || strings.Contains(out, "tablar") {
		t.Fatalf("out=%q err=%v", out, err)
	}
}
