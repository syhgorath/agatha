// Package bench, gerçek modelle ölçümde kullanılan küçük kodlama işlerini,
// puanlamayı ve geçmişle karşılaştırmayı içerir. Oturumu agentd bench kurar.
package bench

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Task, modele verilen tek bir iştir.
type Task struct {
	Name   string
	About  string // listede görünen açıklama
	Prompt string
	files  map[string]string // başlangıçtaki proje
	hidden map[string]string // puanlarken eklenen, modelin görmediği testler
	// needs, bitince dosyada bulunması gereken metindir (dosya → metin).
	needs map[string]string
	// ownTests: modelin yazdığı testler de geçmelidir. Kapalıysa silinirler.
	ownTests bool
}

const fixPrompt = "go test ./... çalıştır, düşen testlerin nedenini bul ve kodu düzelt. Testleri değiştirme."

// Tasks, kolaydan zora işlerdir. Bir iş değişirse adı da değişmeli: geçmişteki
// sonuçlarla karşılaştırma ada göre yapılır.
var Tasks = []Task{
	{
		Name: "tek-hata", About: "tek dosyada bir hatayı düzeltmek",
		Prompt: fixPrompt, files: buggy(false, "aralik"),
	},
	{
		Name: "islev-ekle", About: "dosyanın sonuna işlev ve test eklemek",
		Prompt: `main.go dosyasının sonuna "func Ekle(notlar []Not, metin string) []Not" işlevini ekle: ` +
			`yeni notun ID değeri len(notlar)+1 olur, ancak metin boşsa listeyi değiştirmeden dönsün. ` +
			`main_test.go dosyasında TestEkle testini yaz ve go test ./... ile çalıştır.`,
		files: map[string]string{
			"go.mod": "module notlar\n\ngo 1.26\n",
			"main.go": `package main

import "fmt"

// Not, tek bir nottur.
type Not struct {
	ID    int
	Metin string
}

func main() {
	notlar := []Not{{1, "ilk not"}}
	for _, n := range notlar {
		fmt.Println(n.ID, n.Metin)
	}
}
`,
		},
		hidden: map[string]string{"bench_gizli_test.go": `package main

import "testing"

func TestBenchGizliEkle(t *testing.T) {
	got := Ekle([]Not{{1, "a"}}, "b")
	if len(got) != 2 || got[1] != (Not{2, "b"}) {
		t.Errorf("Ekle = %v", got)
	}
	if got := Ekle([]Not{{1, "a"}}, ""); len(got) != 1 {
		t.Errorf("Ekle with empty text = %v", got)
	}
	main()
}
`},
		needs:    map[string]string{"main_test.go": "func TestEkle("},
		ownTests: true,
	},
	{
		Name: "alti-paket", About: "altı ayrı pakette birer hatayı düzeltmek",
		Prompt: fixPrompt, files: buggy(true, "sayi", "liste", "tarih", "fiyat", "aralik", "sira"),
	},
}

// bugs: paket → hatalı işlev ve onu yakalayan test.
var bugs = map[string]struct{ name, code, check string }{
	"sayi": {"Topla", `func Topla(xs []int) int {
	t := 0
	for i := 1; i < len(xs); i++ {
		t += xs[i]
	}
	return t
}`, `if got := Topla([]int{1, 2, 3}); got != 6 {
		t.Fatalf("Topla([1 2 3]) = %d, want 6", got)
	}`},
	"liste": {"EnBuyuk", `func EnBuyuk(xs []int) int {
	m := 0
	for _, x := range xs {
		if x > m {
			m = x
		}
	}
	return m
}`, `if got := EnBuyuk([]int{-5, -2, -9}); got != -2 {
		t.Fatalf("EnBuyuk([-5 -2 -9]) = %d, want -2", got)
	}`},
	"tarih": {"ArtikYil", `func ArtikYil(y int) bool {
	return y%4 == 0
}`, `if ArtikYil(1900) || !ArtikYil(2000) || !ArtikYil(2024) {
		t.Fatal("ArtikYil: 1900 false, 2000 true, 2024 true olmali")
	}`},
	"fiyat": {"Indirim", `func Indirim(fiyat, yuzde int) int {
	return fiyat - yuzde
}`, `if got := Indirim(200, 10); got != 180 {
		t.Fatalf("Indirim(200, 10) = %d, want 180", got)
	}`},
	"aralik": {"Icinde", `func Icinde(x, alt, ust int) bool {
	return x > alt && x < ust
}`, `if !Icinde(1, 1, 5) || !Icinde(5, 1, 5) || Icinde(6, 1, 5) {
		t.Fatal("Icinde sinirlari dahil etmeli")
	}`},
	"sira": {"Tersten", `func Tersten(xs []int) []int {
	out := make([]int, 0, len(xs))
	for i := len(xs) - 1; i > 0; i-- {
		out = append(out, xs[i])
	}
	return out
}`, `if got := Tersten([]int{1, 2, 3}); len(got) != 3 || got[0] != 3 || got[2] != 1 {
		t.Fatalf("Tersten([1 2 3]) = %v, want [3 2 1]", got)
	}`},
}

// buggy, her pakette bir hata ve onu yakalayan test olan bir proje üretir.
// long dosyaları gerçekçi uzunluğa (yaklaşık 130 satır) getirir: bağlam dolar
// ve model düzenleyeceği yeri bulmak zorunda kalır.
func buggy(long bool, pkgs ...string) map[string]string {
	files := map[string]string{"go.mod": "module uzun\n\ngo 1.26\n"}
	for _, p := range pkgs {
		b := bugs[p]
		pad := func(from, to int) (s string) {
			for i := from; long && i < to; i++ {
				s += fmt.Sprintf("// Yardimci%02d, %s paketinin %d. yardimci islemidir; girdiyi olceklendirip kaydirir.\n"+
					"func Yardimci%02d(x int) int {\n\tif x < %d {\n\t\treturn x * %d\n\t}\n\treturn x + %d\n}\n\n", i, p, i, i, i, i+2, i*3)
			}
			return s
		}
		code := fmt.Sprintf("package %s\n\n%s// %s, testte tanimlanan davranisi saglamalidir.\n%s\n\n%s", p, pad(1, 9), b.name, b.code, pad(9, 17))
		files[p+"/"+p+".go"] = strings.TrimRight(code, "\n") + "\n"
		files[p+"/"+p+"_test.go"] = fmt.Sprintf("package %s\n\nimport \"testing\"\n\nfunc Test%s(t *testing.T) {\n\t%s\n}\n", p, b.name, b.check)
	}
	return files
}

// Setup, işin başlangıç dosyalarını dir'e yazar.
func (t Task) Setup(dir string) error { return writeFiles(dir, t.files) }

func writeFiles(dir string, files map[string]string) error {
	for name, text := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			return err
		}
	}
	return nil
}
