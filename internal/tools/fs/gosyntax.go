package fs

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"path/filepath"
	"slices"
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
		p.args.Path, strings.Join(errs, "\n"), p.wholeDeclHint(content, before))
}

// wholeDeclHint, new_text'te yeniden yazılan ama old_text'te tamamı olmayan
// tanımın dosyadaki satırlarını gösterir.
func (p editPlan) wholeDeclHint(content string, decls []goDecl) string {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	removed := strings.ReplaceAll(p.removed, "\r\n", "\n")
	added := strings.Split(strings.ReplaceAll(p.added, "\r\n", "\n"), "\n")
	for _, d := range decls {
		head := topDeclRe.FindString(lines[d.from])
		if head == "" || strings.Contains(removed, strings.Join(lines[d.from:d.end], "\n")) {
			continue
		}
		for _, l := range added {
			if topDeclRe.FindString(strings.TrimLeft(l, " \t")) != head {
				continue
			}
			from := d.from
			if strings.HasPrefix(strings.TrimSpace(p.args.NewText), "//") {
				from = d.doc
			}
			// Aynı new_text ancak işlevin bir parçası yerine yazıldıysa işe yarar.
			first := slices.IndexFunc(added, func(l string) bool {
				l = strings.TrimSpace(l)
				return l != "" && !strings.HasPrefix(l, "//")
			})
			if added[first] != l || !strings.Contains(strings.Join(lines[d.doc:d.end], "\n"), removed) {
				return fmt.Sprintf("%s already exists at lines %d-%d. Leave it out of new_text; to change it, send its own lines as old_text", d.name, d.from+1, d.end)
			}
			var b strings.Builder
			fmt.Fprintf(&b, "new_text has the whole of %s, but old_text is only a part of it, so the rest would stay in the file. ", d.name)
			if d.end-from > maxHintLines {
				b.WriteString("Send only the lines that change, as old_text and in their new form as new_text")
				return b.String()
			}
			b.WriteString("Send all of these lines, quoted here with indentation shown as read_file shows it, as old_text and keep new_text as it is:")
			for i := range lines {
				lines[i] = ExpandIndent(lines[i])
			}
			writeHintLines(&b, lines, from, d.end)
			return b.String()
		}
	}
	return "new_text replaces exactly the lines of old_text and nothing else: check the braces and quotes. If the change needs several places, send one larger block in a single call"
}
