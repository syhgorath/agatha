package fs

import (
	"bytes"
	"fmt"
	"go/build"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// siblingDecl, aynı paketin başka bir dosyasındaki tanımdır.
type siblingDecl struct {
	name, file string // file, workspace'e göre yoldur
	line       int
	text       string // tanımın ilk satırı
}

// hint, modele o tanımı yerinde nasıl değiştireceğini söyler.
func (d siblingDecl) hint() string {
	s := fmt.Sprintf("To change %s, edit it where it is: set path to %q", d.name, d.file)
	if topDeclRe.MatchString(d.text) {
		s += fmt.Sprintf(", old_text to the line %q and new_text to the whole new form of %s, without a package line", clip(ExpandIndent(d.text)), d.name)
	}
	return s
}

// buildTagRe, bir Go dosyasının derleme koşulu satırıdır.
var buildTagRe = regexp.MustCompile(`(?m)^//(?:go:build| \+build) `)

// alwaysBuilt, dosyanın her platformda derlendiğini söyler. x_linux.go ile
// x_darwin.go aynı işlevi tanımlayabilir.
func alwaysBuilt(dir, name, content string) bool {
	ctx := build.Default
	ctx.GOOS, ctx.GOARCH, ctx.CgoEnabled = "none", "none", true
	ctx.OpenFile = func(string) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader([]byte(content))), nil
	}
	ok, err := ctx.MatchFile(dir, name)
	return err == nil && ok && !buildTagRe.MatchString(content)
}

// packageOf, içeriğin package satırındaki addır; yoksa boştur.
func packageOf(content string) string {
	f, err := parser.ParseFile(token.NewFileSet(), "", content, parser.PackageClauseOnly)
	if err != nil {
		return ""
	}
	return f.Name.Name
}

// siblingDecls, path'in klasöründeki Go dosyalarında match'in seçtiği
// tanımları döner.
func (t *EditFileTool) siblingDecls(path string, match func(content string, d goDecl, first string) bool) []siblingDecl {
	dir := filepath.Dir(path)
	entries, _ := os.ReadDir(dir)
	var out []siblingDecl
	for _, e := range entries {
		file := filepath.Join(dir, e.Name())
		if !e.Type().IsRegular() || filepath.Ext(e.Name()) != ".go" {
			continue
		}
		data, err := os.ReadFile(file)
		if err != nil || !alwaysBuilt(dir, e.Name(), string(data)) {
			continue
		}
		rel, err := filepath.Rel(t.realRoot(), file)
		if err != nil {
			continue
		}
		lines := strings.Split(string(data), "\n")
		for _, d := range goDecls(string(data)) {
			first := strings.TrimRight(lines[d.from], "\r")
			if match(string(data), d, first) {
				out = append(out, siblingDecl{name: d.name, file: filepath.ToSlash(rel), line: d.from + 1, text: first})
			}
		}
	}
	return out
}

// declaredElsewhere, var olmayan bir dosyada değiştirilmek istenen tanımın
// aynı klasördeki gerçek yerini bulur. Ölçümde qwen3:8b ve qwen3:14b dosya adını
// işlevin adından uydurdu ("liste/enbuyuk.go"; işlev liste/liste.go'daydı).
// Birden çok yerde varsa hangisinin istendiği bilinmez.
func (t *EditFileTool) declaredElsewhere(args editArgs) (siblingDecl, bool) {
	path, err := resolveNewInRoot(t.Root, args.Path)
	if err != nil || !strings.EqualFold(filepath.Ext(path), ".go") {
		return siblingDecl{}, false
	}
	for _, text := range []string{args.OldText, args.NewText} {
		heads := topDeclRe.FindAllString(text, -1)
		found := t.siblingDecls(path, func(_ string, _ goDecl, first string) bool {
			head := topDeclRe.FindString(first)
			return head != "" && slices.Contains(heads, head)
		})
		if len(found) > 0 {
			return found[0], len(found) == 1
		}
	}
	return siblingDecl{}, false
}

// redeclares, düzenlemenin aynı pakette başka bir dosyada duran bir tanımı
// ikinci kez yapmasını reddeder: paket artık derlenmezdi. Ölçümde model, var
// olmayan dosya hatasından sonra işlevi dört pakette yeni bir dosyaya yazdı.
// before, dosyanın düzenlemeden önceki içeriğidir; orada zaten bulunan
// tanımlar sayılmaz. main'i olan iki dosya ayrı ayrı çalıştırılan programlardır.
func (t *EditFileTool) redeclares(p editPlan, before string) error {
	if !alwaysBuilt(filepath.Dir(p.path), filepath.Base(p.path), p.updated) {
		return nil
	}
	pkg := packageOf(p.updated)
	old, added := map[string]bool{}, map[string]bool{}
	for _, d := range goDecls(before) {
		old[d.name] = true
	}
	hasMain := false
	for _, d := range goDecls(p.updated) {
		added[d.name] = !old[d.name]
		hasMain = hasMain || d.name == "main"
	}
	program := pkg == "main" && hasMain
	found := t.siblingDecls(p.path, func(content string, d goDecl, _ string) bool {
		return added[d.name] && packageOf(content) == pkg &&
			!(program && slices.ContainsFunc(goDecls(content), func(d goDecl) bool { return d.name == "main" }))
	})
	if len(found) == 0 {
		return nil
	}
	d := found[0]
	return fmt.Errorf("INVALID_ARGS: nothing was written, because %s is already declared in %s at line %d, in the same package, which would not compile with a second one. %s. To move it to %s, delete it there first",
		d.name, d.file, d.line, d.hint(), p.args.Path)
}
