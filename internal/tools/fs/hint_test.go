package fs

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func editError(t *testing.T, content, old string) string {
	t.Helper()
	root := t.TempDir()
	write(t, filepath.Join(root, "m.go"), content)
	a := (&EditFileTool{Root: root}).Assess(editArgsJSON("m.go", old, "yeni"))
	if a.Err == nil {
		t.Fatal("expected old_text not found")
	}
	return a.Err.Error()
}

func wantAll(t *testing.T, msg string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(msg, p) {
			t.Errorf("error lacks %q:\n%s", p, msg)
		}
	}
}

// Gerçek denemede model iki fonksiyonu tek blokta istedi ve aralarındaki yorum
// satırını atladı; hata yalnızca "tekrar oku" dediği için aynı çağrıyı tekrarladı.
func TestEditHintShowsWhereTextDiverges(t *testing.T) {
	content := "package m\n\nfunc A() {\n\ta()\n}\n\n// B yorumu.\nfunc B() {\n\tb()\n}\n"
	wantAll(t, editError(t, content, "func A() {\n\ta()\n}\n\nfunc B() {\n\tb()\n}"),
		"matches from line 3", `line 7 of the file is "// B yorumu."`, `old_text has "func B() {"`, `4 | "    a()"`, `7 | "// B yorumu."`)
	wantAll(t, editError(t, content, "\tb()\n}\nfunc C() {}"), "to the end of the file", `"func C() {}"`)
}

// Gerçek denemede model "package" satırını doğrudan dosyanın aşağısındaki
// fonksiyona bağladı; ipucu o fonksiyonu göstermeli, dosyanın başını değil.
func TestEditHintFindsTheIntendedLines(t *testing.T) {
	content := "package m\n\n" + strings.Repeat("// Yardimci.\nfunc Y() {}\n\n", 20) + "// A yorumu.\nfunc A(x int) bool {\n\treturn x > 1\n}\n"
	msg := editError(t, content, "package m\n\nfunc A(x int) bool {\n\treturn x > 1\n}")
	wantAll(t, msg, "Only lines 3-5 of old_text match, at lines 64-66", `"// A yorumu." in the file`, "use only them as old_text", `65 | "    return x > 1"`)
	if strings.Contains(msg, "Yardimci") {
		t.Errorf("unrelated lines shown:\n%s", msg)
	}
	// Kapanış ayraçları ve boş satırlar ortak bölüm sayılmaz.
	wantAll(t, editError(t, "}\n\n}\n\nfunc Hedef() {\n\teski()\n}\n", "func Hedef() {\n\tyeni()\n}\n\n}"), "matches from line 5", `"eski()" where old_text has "yeni()"`)
	// Dosyanın ilk satırından başlayan ortak bölümden önce fazladan satır.
	wantAll(t, editError(t, "func A() {\n\ta()\n}\n", "package m\nfunc A() {\n\ta()\n}"), "missing (start of file)", "lines 1-3 of the file")
}

func TestEditHintWithoutAnyMatch(t *testing.T) {
	wantAll(t, editError(t, "package m\n\nvar x = alt\n", "return value > a"), `No line of old_text, which starts with "return value > a"`, `3 | "var x = alt"`)
	if msg := editError(t, strings.Repeat("satir\n", maxHintLines+1), "yok"); strings.Contains(msg, "satir") {
		t.Errorf("long file dumped into the error:\n%s", msg)
	}
	long := "ilk\n" + strings.Repeat("x\n", 40)
	if msg := editError(t, long, "ilk\n"+strings.Repeat("x\n", 35)+"farkli"); strings.Contains(msg, " | ") || !strings.Contains(msg, "smaller part") {
		t.Errorf("long block dumped into the error:\n%s", msg)
	}
	if msg := editError(t, strings.Repeat("ş", 400), "yok"); len(msg) > 600 {
		t.Errorf("long line not clipped: %d bytes", len(msg))
	}
}

// Gerçek denemede model Go paket adını ("uzun/aralik") klasör yolu sandı.
func TestNotFoundSuggestsExistingPath(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	write(t, filepath.Join(root, "aralik", "aralik.go"), "package aralik\n")
	write(t, filepath.Join(outside, "gizli.txt"), "s")
	mustSymlink(t, filepath.Join(outside, "gizli.txt"), filepath.Join(root, "gizli.txt"))

	for p, want := range map[string]string{
		"uzun/aralik/aralik.go": `did you mean "aralik/aralik.go"?`,
		"uzun/aralik":           `did you mean "aralik"?`,
	} {
		_, err := ResolveInRoot(root, p)
		if !errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), root) {
			t.Errorf("%s: %v", p, err)
		}
	}
	for _, p := range []string{"uzun/yok.go", "yok.go", "uzun/gizli.txt"} {
		if _, err := ResolveInRoot(root, p); !errors.Is(err, ErrNotFound) || strings.Contains(err.Error(), "did you mean") {
			t.Errorf("%s: %v", p, err)
		}
	}
	for _, p := range []string{"../aralik", filepath.Join(outside, "aralik")} {
		if _, err := ResolveInRoot(root, p); !errors.Is(err, ErrOutsideRoot) || strings.Contains(err.Error(), "did you mean") {
			t.Errorf("%s: %v", p, err)
		}
	}
}

// Ölçümde modeller dosyayı okumadan fonksiyonun gövdesini tahmin etti; hata
// uzun dosyada hiçbir gerçek satır göstermediği için tahmin sürdü.
func TestEditHintShowsTheRealDeclaration(t *testing.T) {
	filler := strings.Repeat("func Y() {}\n\n", 20)
	content := "package m\n\n" + filler + "func (l *Liste) EnBuyuk(xs []int) int {\n\tm := 0\n\n\tfor _, x := range xs {\n\t\tm = x\n\t}\n\treturn m\n}\n\nfunc Z() int {\n\treturn enBuyuk\n}\n"
	msg := editError(t, content, "func EnBuyuk(s []int) int {\n\tenBuyuk := 0\n}")
	wantAll(t, msg, "EnBuyuk is at line 43", `43 | "func (l *Liste) EnBuyuk(xs []int) int {"`, `49 | "    return m"`, `50 | "}"`)
	if strings.Contains(msg, "func Z") || strings.Contains(msg, "func Y") {
		t.Errorf("unrelated lines shown:\n%s", msg)
	}
	// Başka bir fonksiyonda rastlantıyla geçen satır yanıltmamalı.
	wantAll(t, editError(t, content, "func EnBuyuk(s []int) int {\n\treturn enBuyuk\n}"), "EnBuyuk is at line 43")
	// Python: kapanış ayracı yok, girinti sınırı belirler.
	py := strings.Repeat("x = 1\n", 40) + "class A:\n    def f(self):\n        return 1\n\n    def g(self):\n        return 2\n"
	msg = editError(t, py, "    def f(self, a):\n        return a")
	wantAll(t, msg, "f is at line 42", `43 | "        return 1"`)
	if strings.Contains(msg, "def g") {
		t.Errorf("the next function is shown:\n%s", msg)
	}
	// Aynı adda iki tanım varsa tahmin edilmez; uzun gövde kırpılır.
	if msg := editError(t, filler, "func Y() {\n\tbaska()\n}"); strings.Contains(msg, " | ") {
		t.Errorf("ambiguous name was guessed:\n%s", msg)
	}
	if msg := editError(t, "func U() {\n"+strings.Repeat("\ta()\n", 60)+"}\n", "func U(x int) {\n\tb()\n}"); strings.Count(msg, " | ") != maxHintLines {
		t.Errorf("long body:\n%s", msg)
	}
}
