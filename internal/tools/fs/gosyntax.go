package fs

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"path/filepath"
	"strings"
)

// maxSyntaxErrors, bildirilen en fazla yazım hatasıdır (satır başına bir).
const maxSyntaxErrors = 3

// syntaxErrors, bir Go dosyasının yazım hatalarını satırlarıyla döner; dosya
// Go değilse ya da hata yoksa boştur. Gerçek denemede qwen3:8b kaçırılmamış
// tırnaklı bir test dosyası yazdı, derleyici çıktısından hatayı bulamadı ve
// aynı içeriği yeniden göndererek bütçesini bitirdi.
func syntaxErrors(path, content string) []string {
	if !strings.EqualFold(filepath.Ext(path), ".go") {
		return nil
	}
	_, err := parser.ParseFile(token.NewFileSet(), "", content, parser.SkipObjectResolution)
	var list scanner.ErrorList
	if !errors.As(err, &list) {
		return nil
	}
	list.RemoveMultiples()
	lines := strings.Split(content, "\n")
	var out []string
	for _, e := range list[:min(len(list), maxSyntaxErrors)] {
		text := ""
		if n := e.Pos.Line; n >= 1 && n <= len(lines) {
			text = strings.TrimSpace(lines[n-1])
		}
		if r := []rune(text); len(r) > 160 {
			text = string(r[:160]) + " …"
		}
		out = append(out, fmt.Sprintf("line %d: %s: %s", e.Pos.Line, e.Msg, text))
	}
	return out
}

// syntaxNote, yazılan dosyadaki hataları modele nasıl düzelteceğiyle söyler.
func syntaxNote(path, content string) string {
	errs := syntaxErrors(path, content)
	if len(errs) == 0 {
		return ""
	}
	return fmt.Sprintf("NOTE: %s was written, but it is not valid Go and will not compile:\n%s\n"+
		"Fix these lines before you run anything. Send only the wrong lines as old_text, not the whole file. "+
		"A double quote inside a \"...\" string must be written as \\\", or put the string between backquotes.\n", path, strings.Join(errs, "\n"))
}

// goDecl, en dış düzeydeki bir işlevin ya da tipin adı ve satır aralığıdır
// (0'dan başlar, end dahil değildir). doc, üstündeki açıklamanın ilk satırıdır.
type goDecl struct {
	name           string // "Topla", "(*T).Topla"
	doc, from, end int
}

// goDecls, derlenebilir bir dosyanın işlevlerini ve tiplerini döner. init ile
// "_" birden çok kez tanımlanabildiği için sayılmaz.
func goDecls(content string) []goDecl {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", content, parser.SkipObjectResolution|parser.ParseComments)
	if err != nil {
		return nil
	}
	var out []goDecl
	add := func(name string, doc *ast.CommentGroup, n ast.Node) {
		d := goDecl{name: name, from: fset.Position(n.Pos()).Line - 1, end: fset.Position(n.End()).Line}
		d.doc = d.from
		if doc != nil {
			d.doc = fset.Position(doc.Pos()).Line - 1
		}
		out = append(out, d)
	}
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			switch {
			case d.Name.Name == "_":
			case d.Recv != nil && len(d.Recv.List) == 1:
				add("("+receiver(d.Recv.List[0].Type)+")."+d.Name.Name, d.Doc, d)
			case d.Name.Name != "init":
				add(d.Name.Name, d.Doc, d)
			}
		case *ast.GenDecl:
			for _, s := range d.Specs {
				if t, ok := s.(*ast.TypeSpec); ok && t.Name.Name != "_" {
					add(t.Name.Name, d.Doc, d)
				}
			}
		}
	}
	return out
}

// receiver, metodun tipinin adıdır; aynı metot T ve *T için iki kez
// tanımlanamadığından yıldız ve tip parametreleri atılır.
func receiver(e ast.Expr) string {
	for {
		switch t := e.(type) {
		case *ast.StarExpr:
			e = t.X
		case *ast.IndexExpr:
			e = t.X
		case *ast.IndexListExpr:
			e = t.X
		case *ast.ParenExpr:
			e = t.X
		case *ast.Ident:
			return t.Name
		default:
			return ""
		}
	}
}

// breaksGo, yazımı doğru olan bir Go dosyasını derlenmez hale getiren
// düzenlemeyi reddeder: yazım hatası ya da ikinci kez yapılan bir tanım.
// Ölçümde qwen3:14b yalnızca return satırını old_text olarak verip new_text'e
// bütün işlevi yazdı; dosyada func satırı ikilendi ve model onu onaramadı.
// Zaten bozuk olan dosya onarılabilsin diye serbesttir.
func (p editPlan) breaksGo(content string) error {
	if len(syntaxErrors(p.path, content)) > 0 {
		return nil
	}
	before := goDecls(content)
	errs := syntaxErrors(p.path, p.updated)
	if len(errs) == 0 {
		count := map[string]int{}
		for _, d := range before {
			count[d.name]--
		}
		seen := map[string]bool{}
		for _, d := range goDecls(p.updated) {
			if count[d.name]++; count[d.name] > 0 && seen[d.name] {
				errs = append(errs, fmt.Sprintf("line %d: %s is declared twice", d.from+1, d.name))
			}
			seen[d.name] = true
		}
		errs = errs[:min(len(errs), maxSyntaxErrors)]
	}
	if len(errs) == 0 {
		return nil
	}
	return fmt.Errorf("INVALID_ARGS: nothing was changed, because %s is valid Go now and would not compile after this edit:\n%s\n%s",
		p.args.Path, strings.Join(errs, "\n"), p.repeatHint(content, before))
}

// wholeDecl, new_text tek bir tanımın tamamıysa ve old_text dosyadaki aynı
// tanımın içindeyse o tanımın tamamını değiştiren düzenlemeyi ve tanımın adını
// döner; değilse ad boştur. Ölçümde qwen3:14b'ye old_text olarak göndereceği
// satırlar hazır gösterilince de altı denemenin ikisinde eksik kopyaladı.
func (p editPlan) wholeDecl(content string) (whole editArgs, name string) {
	decl, _, ok := oneDecl(p.args.NewText)
	if !ok || strings.Contains(content, "\r\n") {
		return whole, ""
	}
	lines := strings.Split(content, "\n")
	for _, d := range goDecls(content) {
		if d.name != decl.name || !strings.Contains(strings.Join(lines[d.doc:d.end], "\n"), strings.Trim(p.removed, "\n")) {
			continue
		}
		from := d.from
		if decl.doc < decl.from {
			from = d.doc
		}
		whole = p.args
		whole.OldText = strings.Join(lines[from:d.end], "\n")
		return whole, d.name
	}
	return whole, ""
}

// repeatHint, new_text'te yeniden yazılan ama old_text'te tamamı olmayan
// tanımın dosyadaki yerini söyler.
func (p editPlan) repeatHint(content string, decls []goDecl) string {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	removed := strings.ReplaceAll(p.removed, "\r\n", "\n")
	for _, d := range decls {
		head := topDeclRe.FindString(lines[d.from])
		if head == "" || strings.Contains(removed, strings.Join(lines[d.from:d.end], "\n")) {
			continue
		}
		for _, l := range strings.Split(p.added, "\n") {
			if topDeclRe.FindString(strings.TrimLeft(l, " \t")) == head {
				return fmt.Sprintf("%s already exists at lines %d-%d. Leave it out of new_text; to change it, send its own lines as old_text", d.name, d.from+1, d.end)
			}
		}
	}
	return "new_text replaces exactly the lines of old_text and nothing else: check the braces and quotes. If the change needs several places, send one larger block in a single call"
}

// oneDecl, metin tek bir işlevin ya da tipin tamamıysa onu ve ilk satırını döner.
func oneDecl(text string) (d goDecl, first string, ok bool) {
	src := "package p\n" + strings.ReplaceAll(text, "\r\n", "\n")
	f, err := parser.ParseFile(token.NewFileSet(), "", src, parser.SkipObjectResolution)
	decls := goDecls(src)
	if err != nil || len(f.Decls) != 1 || len(decls) != 1 {
		return d, "", false
	}
	return decls[0], strings.TrimSpace(strings.Split(src, "\n")[decls[0].from]), true
}

// guessedDecl, old_text'i dosyada bulunmayan düzenlemede gövdesi tahmin edilmiş
// işlevi arar: old_text ve new_text aynı tek tanımın tamamıysa ve old_text'in
// ilk satırı dosyadakiyle aynıysa dosyadaki tanımın satır aralığını döner.
// Ölçümde qwen3:14b işlevlerin doğru yeni halini gönderdi ama eski gövdeyi
// okumadan tahmin etti; aynı koşuda 12 düzenleme düştü ve iş yarıda kaldı.
//
// Model gerçek gövdeyi görmediği için uzun tanımlar kabul edilmez; kısa
// olanın silinen satırları sonuçta modele gösterilir.
func guessedDecl(args editArgs, content string) (d goDecl, ok bool) {
	was, first, ok1 := oneDecl(args.OldText)
	now, _, ok2 := oneDecl(args.NewText)
	if !ok1 || !ok2 || was.name != now.name || strings.Contains(content, "\r\n") {
		return d, false
	}
	lines := strings.Split(content, "\n")
	n := 0
	for _, c := range goDecls(content) {
		if c.name == was.name && strings.TrimSpace(lines[c.from]) == first {
			d, n = c, n+1
			if now.doc < now.from {
				d.from = c.doc
			}
		}
	}
	return d, n == 1 && d.end-d.from <= maxHintLines
}
