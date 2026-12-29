package fs

import (
	"errors"
	"fmt"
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
