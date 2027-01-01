package fs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/security"
)

// maxPreviewLines, onay kartındaki diff önizlemesinin taraf başına en fazla satırıdır.
const maxPreviewLines = 20

// EditFileTool, bir dosyada tam olarak bir kez geçen metin bloğunu yenisiyle
// değiştirir; old_text boşsa yeni bir dosya oluşturur, append ile var olan
// dosyanın sonuna ekler. Dosyaları değiştirdiği
// için her çağrı kullanıcı onayı gerektirir.
type EditFileTool struct {
	Root string
	Seen *Seen // read_file ile ortak; nil: izlenmez

	mu      sync.Mutex
	checked map[string]checkedEdit // argümanlar → Assess'in değerlendirdiği düzenleme
}

// checkedEdit, onay kartında silineceği gösterilen metindir.
type checkedEdit struct {
	removed string
	create  bool
}

type editArgs struct {
	Path    string `json:"path"`
	OldText string `json:"old_text"`
	NewText string `json:"new_text"`
	Append  bool   `json:"append"`
}

func (t *EditFileTool) Definition() llm.ToolDef {
	return llm.ToolDef{
		Type: "function",
		Function: llm.FunctionDef{
			Name: "edit_file",
			Description: "Replace one block of text in a workspace file, or create a new file. To create a file, set old_text to an empty string and new_text to the whole content. To add text at the end of an existing file, set append to true, old_text to an empty string and new_text to only the new lines. Otherwise old_text must appear exactly once in the file; " +
				"include enough surrounding lines to make it unique. Write indentation with spaces, as read_file shows it; " +
				"it is converted to the file's own indentation (tabs or spaces). Every edit needs the user's approval.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":     map[string]any{"type": "string", "description": "File path relative to the workspace root"},
					"old_text": map[string]any{"type": "string", "description": "Exact existing text to replace (must occur exactly once); empty string to create a new file"},
					"new_text": map[string]any{"type": "string", "description": "Replacement text, or the whole content of a new file"},
					"append":   map[string]any{"type": "boolean", "description": "true: add new_text at the end of an existing file; old_text must be empty"},
				},
				"required": []string{"path", "old_text", "new_text"},
			},
		},
	}
}

// Assess, düzenlemeyi diske dokunmadan doğrular ve onay kartını hazırlar.
// Geçersiz bir düzenleme kullanıcıya sorulmadan modele hata olarak döner.
// Karttaki fark, dosyaya yazılacak metnin tam kendisidir (girinti çevrilmiş hali).
func (t *EditFileTool) Assess(argsJSON string) security.Assessment {
	p, err := t.prepare(argsJSON)
	if err != nil {
		// Sürdürülen oturumda, yapılmış bir düzenleme yeniden değerlendirilince
		// old_text artık bulunmaz; motor onun bir düzenleme olduğunu yine bilmeli.
		var args struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal([]byte(argsJSON), &args)
		return security.Assessment{Decision: security.PolicyRequiresApproval, Err: err, Transactional: true, Docs: security.OnlyDocs(args.Path)}
	}
	t.mu.Lock()
	if t.checked == nil {
		t.checked = map[string]checkedEdit{}
	}
	t.checked[argsJSON] = checkedEdit{p.removed, p.create}
	t.mu.Unlock()
	rel, _ := filepath.Rel(t.realRoot(), p.path)
	kind := "edit_file "
	if p.create {
		kind = "edit_file yeni dosya "
	} else if p.args.Append {
		kind = "edit_file sonuna ekle "
	}
	detail := preview(p.removed, p.added)
	if errs := syntaxErrors(p.path, p.updated); len(errs) > 0 {
		detail += "\n⚠ Bu haliyle derlenmez: " + errs[0]
	}
	return security.Assessment{
		Decision:      security.PolicyRequiresApproval,
		Transactional: true,
		Docs:          security.OnlyDocs(p.path),
		Risk:          security.RiskMedium,
		Summary:       fmt.Sprintf("%s%s (+%d, -%d)", kind, filepath.ToSlash(rel), lineCount(p.added), lineCount(p.removed)),
		Detail:        detail,
	}
}

func (t *EditFileTool) Execute(_ context.Context, argsJSON string) (string, error) {
	p, err := t.prepare(argsJSON)
	if err != nil {
		return "", err
	}
	t.mu.Lock()
	shown, ok := t.checked[argsJSON]
	delete(t.checked, argsJSON)
	t.mu.Unlock()
	if ok && shown != (checkedEdit{p.removed, p.create}) {
		return "", errChanged
	}
	if p.create {
		if err := createFile(p.path, p.updated); err != nil {
			return "", pathError(p.args.Path, err)
		}
		t.Seen.wrote(p.path, "", p.updated)
		return fmt.Sprintf("%s oluşturuldu (+%d satır).\n", p.args.Path, lineCount(p.added)) + syntaxNote(p.args.Path, p.updated), nil
	}
	info, err := os.Stat(p.path)
	if err != nil {
		return "", pathError(p.args.Path, err)
	}
	if err := writeAtomic(p.path, p.before, []byte(p.updated), info.Mode().Perm()); errors.Is(err, errChanged) {
		return "", err
	} else if err != nil {
		return "", pathError(p.args.Path, err)
	}
	t.Seen.wrote(p.path, p.before, p.updated)
	return fmt.Sprintf("%s güncellendi (+%d, -%d satır).\n", p.args.Path, lineCount(p.added), lineCount(p.removed)) + p.note + syntaxNote(p.args.Path, p.updated), nil
}

// editPlan, doğrulanmış bir düzenlemedir: removed dosyadan çıkan, added
// dosyaya giren metnin kendisidir; updated dosyanın yeni içeriğidir.
type editPlan struct {
	args           editArgs
	path           string
	create         bool   // dosya yok, oluşturulacak
	before         string // dosyanın hazırlık anındaki içeriği
	updated        string
	removed, added string
	note           string // düzenleme istenenden farklı uygulandıysa modele söylenir
}

// prepare, argümanları ayrıştırır, yolu jail'e hapseder ve old_text'in
// dosyada tam olarak bir kez geçtiğini doğrular. old_text birebir geçmiyorsa
// satırlar girinti genişliğine göre eşleştirilir (read_file tabları boşluk
// gösterir, bkz. TabWidth). Her iki durumda new_text'in girintisi dosyanın
// kendi biçimine çevrilir.
//
// Tutmayan metin iki durumda daha denenir: yalnızca boş satırlarda ayrılıyorsa
// ve satır sonları yerine "\n" karakterleri yazılmışsa (bkz. unescapeArgs).
// İkisinde de dosyada tek bir yere uymalıdır; kart gerçek farkı gösterir.
// Sağlam bir Go dosyasını bozan düzenleme reddedilir (bkz. breaksGo, wholeDecl).
func (t *EditFileTool) prepare(argsJSON string) (editPlan, error) {
	var args editArgs
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return editPlan{}, fmt.Errorf("INVALID_ARGS: %w", err)
	}
	if args.Append && strayOldText(args) {
		args.OldText = ""
	}
	p, err := t.plan(args)
	if errors.Is(err, errOldText) && t.Seen.stale(p.path, p.before) {
		return p, fmt.Errorf("%w\n%s", err, msgStale)
	}
	if errors.Is(err, errOldText) && strings.EqualFold(filepath.Ext(args.Path), ".go") {
		if q, qerr := t.replaceGuessed(args, p.path); qerr != nil || q.path != "" {
			p, err = q, qerr
		}
	}
	if err == nil && args.Append && strings.EqualFold(filepath.Ext(args.Path), ".go") && p.repeatedDecl() {
		return p, fmt.Errorf("INVALID_ARGS: nothing was added, because %s already declares a function or type of new_text. To change it, leave append out and send its lines as old_text", args.Path)
	}
	if err == nil && wholeGoFile(p.args) && p.repeatedDecl() {
		data, err := os.ReadFile(p.path)
		if err != nil {
			return p, pathError(p.args.Path, err)
		}
		return p, fmt.Errorf("INVALID_ARGS: nothing was changed, because old_text is only a part of the file and the rest would stay below the new text: %s", wholeFileHint(p.args, string(data)))
	}
	if err == nil && p.create && strings.EqualFold(filepath.Ext(args.Path), ".go") {
		return p, t.redeclares(p, "")
	}
	if err == nil && strings.EqualFold(filepath.Ext(args.Path), ".go") {
		data, err := os.ReadFile(p.path)
		if err != nil {
			return p, pathError(p.args.Path, err)
		}
		broken := p.breaksGo(string(data))
		if broken == nil {
			return p, t.redeclares(p, string(data))
		}
		if whole, name := p.wholeDecl(string(data)); name != "" {
			if t.Seen.stale(p.path, string(data)) {
				return p, fmt.Errorf("%w\n%s", broken, msgStale)
			}
			if q, err := t.plan(whole); err == nil && q.breaksGo(string(data)) == nil {
				q.note = fmt.Sprintf("NOTE: new_text is the whole of %s, so all of it was replaced, not only old_text.\n", name)
				return q, t.redeclares(q, string(data))
			}
		}
		return p, broken
	}
	return p, err
}

// errOldText, old_text'in dosyada bulunmadığını söyler.
var errOldText = errors.New("INVALID_ARGS: old_text not found")

// replaceGuessed, gövdesi tahmin edilmiş bir tanımı bütünüyle değiştirir
// (bkz. guessedDecl). Uygulanamıyorsa boş bir plan döner.
func (t *EditFileTool) replaceGuessed(args editArgs, path string) (editPlan, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return editPlan{}, pathError(args.Path, err)
	}
	d, ok := guessedDecl(args, string(data))
	if !ok {
		return editPlan{}, nil
	}
	lines := strings.Split(string(data), "\n")
	args.OldText = strings.Join(lines[d.from:d.end], "\n")
	args.NewText = strings.Trim(args.NewText, "\r\n")
	p, err := t.plan(args)
	if args.OldText == args.NewText || err == nil && p.updated == string(data) {
		return editPlan{}, fmt.Errorf("INVALID_ARGS: nothing was changed, because %s in %s is already exactly like new_text", d.name, args.Path)
	}
	if err != nil {
		return editPlan{}, nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "NOTE: old_text was not the real text of %s, but its first line matched, so the whole of %s was replaced. These lines were removed; if new_text lost something that is needed, add it back:", d.name, d.name)
	writeHintLines(&b, lines, d.from, d.end)
	p.note = b.String() + "\n"
	return p, nil
}

func (t *EditFileTool) plan(args editArgs) (editPlan, error) {
	p := editPlan{args: args}
	switch {
	case args.Path == "":
		return p, fmt.Errorf("INVALID_ARGS: path is required")
	case args.OldText == "" && args.NewText == "":
		return p, fmt.Errorf("INVALID_ARGS: old_text and new_text are both empty")
	case args.Append && args.OldText != "":
		return p, fmt.Errorf("INVALID_ARGS: append adds new_text at the end of the file, so old_text must be an empty string and new_text only the new lines. To replace old_text instead, leave append out")
	case args.Append && strings.TrimSpace(args.NewText) == "":
		return p, fmt.Errorf("INVALID_ARGS: new_text has nothing to append")
	case args.OldText == "" && strings.HasSuffix(args.Path, "/"):
		return p, fmt.Errorf("INVALID_ARGS: %s is a directory path; give the path of the file, missing directories are created with it", args.Path)
	case args.OldText == args.NewText:
		return p, fmt.Errorf("INVALID_ARGS: old_text and new_text are identical, so nothing would change. Find the line that is wrong and send only that line as old_text and its corrected form as new_text")
	}

	path, err := ResolveInRoot(t.Root, args.Path)
	switch {
	case errors.Is(err, ErrNotFound) && args.OldText == "":
		p.create = true
		if path, err = resolveNewInRoot(t.Root, args.Path); err != nil {
			return p, err
		}
	case errors.Is(err, ErrNotFound):
		if d, ok := t.declaredElsewhere(args); ok {
			return p, fmt.Errorf("%w. %s is in %s at line %d. %s", err, d.name, d.file, d.line, d.hint())
		}
		return p, fmt.Errorf("%w. To create a new file, set old_text to an empty string", err)
	case err != nil:
		return p, err
	}
	// .git içindeki bir dosya, sonraki git komutlarına kod çalıştırtabilir.
	if rel, err := filepath.Rel(t.realRoot(), path); err != nil || slices.ContainsFunc(strings.Split(filepath.ToSlash(rel), "/"),
		func(part string) bool { return strings.EqualFold(part, ".git") }) {
		return p, fmt.Errorf("PERMISSION_DENIED: files inside .git cannot be edited: %s", args.Path)
	}
	if p.create {
		if err := missingPackage(args, filepath.Dir(path)); err != nil {
			return p, err
		}
		p.path = path
		p.added = reindent(args.NewText, tabStyle(path, nil, nil), false)
		p.updated = p.added
		return p, nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return p, pathError(args.Path, err)
	}
	if info.IsDir() {
		return p, fmt.Errorf("INVALID_ARGS: %s is a directory", args.Path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return p, pathError(args.Path, err)
	}
	content := string(data)
	p.path, p.before = path, content
	if args.Append && content != "" {
		if strings.TrimSpace(content) != "" && wholeGoFile(args) {
			return p, fmt.Errorf("INVALID_ARGS: nothing was added: %s", wholeFileHint(args, content))
		}
		return p, p.appendText(content)
	}
	if args.OldText == "" {
		if strings.TrimSpace(content) != "" {
			return p, fmt.Errorf("INVALID_ARGS: %s already exists; old_text is required to change it. Read the file and copy the text you want to replace%s", args.Path, appendHint(args, content))
		}
		p.added = reindent(args.NewText, tabStyle(path, nil, nil), false) // boş dosya doldurulur
		p.updated = p.added
		return p, nil
	}
	lines := strings.Split(content, "\n")

	switch n := strings.Count(content, args.OldText); {
	case n == 1:
		at := strings.Index(content, args.OldText)
		first := strings.Count(content[:at], "\n")
		region := lines[first : first+strings.Count(args.OldText, "\n")+1]
		lineStart := at == 0 || content[at-1] == '\n'
		p.removed = args.OldText
		p.added = reindent(args.NewText, tabStyle(path, region, lines), !lineStart)
		p.updated = content[:at] + p.added + content[at+len(args.OldText):]
		return p, nil
	case n > 1:
		return p, ambiguous(args, content, n)
	}

	want := textLines(args.OldText)
	if strings.TrimSpace(args.OldText) != "" {
		newText := args.NewText
		m := matchIndented(lines, want)
		if len(m) == 0 {
			// Yalnızca boş satırlarda ayrılan metin. Baştaki ve sondaki boş
			// satırlarda dosyanın kendi hali kalır.
			if m = matchIgnoringBlanks(lines, want); len(m) > 0 {
				newText = strings.Join(trimBlankLines(strings.Split(newText, "\n")), "\n")
			}
		}
		switch len(m) {
		case 1:
			i, k := m[0].at, m[0].n
			region := lines[i : i+k]
			crlf := strings.HasSuffix(region[0], "\r")
			var added []string
			if newText != "" {
				added = textLines(reindent(strings.ReplaceAll(newText, "\r\n", "\n"), tabStyle(path, region, lines), false))
				if crlf {
					for j := range added {
						added[j] += "\r"
					}
				}
			}
			out := append(append(append([]string{}, lines[:i]...), added...), lines[i+k:]...)
			p.updated = strings.Join(out, "\n")
			p.removed = strings.Join(region, "\n")
			p.added = strings.Join(added, "\n")
			return p, nil
		case 0:
		default:
			return p, ambiguous(args, content, len(m))
		}
	}
	if escapedLines(args.OldText) {
		if dec, ok := unescapeArgs(args); ok {
			if q, err := t.plan(dec); err == nil {
				return q, nil
			}
		}
		return p, fmt.Errorf("%w in %s; %s%s", errOldText, args.Path, msgEscaped, mismatchHint(content, unescaper.Replace(args.OldText)))
	}
	return p, fmt.Errorf("%w in %s; read the file again and copy the exact text%s", errOldText, args.Path, mismatchHint(content, args.OldText))
}

// ambiguous, old_text dosyada birden çok yere uyduğunda dönen hatadır.
func ambiguous(args editArgs, content string, n int) error {
	return fmt.Errorf("INVALID_ARGS: old_text occurs %d times in %s; include more surrounding lines to make it unique%s", n, args.Path, appendHint(args, content))
}

// appendHint, satır ekleyen bir düzenleme yerini bulamadığında append'i
// önerir. Gerçek denemede qwen3:8b ve qwen3:14b dosyanın sonuna fonksiyon
// eklemek için old_text'e yalnızca "}" yazdı ve aynı hatayla bütçesini
// bitirdi; dosyanın son satırları hazır verilince de onları yanlış kopyaladı.
func appendHint(args editArgs, content string) string {
	if lineCount(args.NewText) <= lineCount(args.OldText) {
		return ""
	}
	if wholeGoFile(args) {
		return ". " + wholeFileHint(args, content)
	}
	return ". To add text at the end of the file, set append to true, old_text to an empty string and new_text to only the new lines"
}

// wholeGoFile, new_text'in bir parça değil bütün bir Go dosyası olduğunu
// (package satırıyla başladığını) söyler.
func wholeGoFile(args editArgs) bool {
	if !strings.EqualFold(filepath.Ext(args.Path), ".go") {
		return false
	}
	f, err := parser.ParseFile(token.NewFileSet(), "", args.NewText, parser.PackageClauseOnly)
	return err == nil && f.Name != nil
}

// missingPackage, package satırı olmayan yeni bir Go dosyasını reddeder; öyle
// bir dosya hiç derlenmez. Ölçümde qwen3:8b henüz olmayan test dosyasına
// append ile yalnızca test fonksiyonunu ekledi ve sonra dosyayı onaramadı.
func missingPackage(args editArgs, dir string) error {
	_, err := parser.ParseFile(token.NewFileSet(), "", args.NewText, parser.PackageClauseOnly)
	if err == nil || !strings.EqualFold(filepath.Ext(args.Path), ".go") {
		return nil
	}
	line := "a package line"
	if name := packageIn(dir); name != "" {
		line = fmt.Sprintf("%q, the package of the other files in its directory", "package "+name)
	}
	return fmt.Errorf("INVALID_ARGS: %s does not exist yet, so new_text must be the whole file: start it with %s, then the imports it needs", args.Path, line)
}

// packageIn, dizindeki Go dosyalarının paket adıdır; yoksa boştur. Test
// dosyaları "x_test" paketinde olabildiği için sona kalır.
func packageIn(dir string) string {
	entries, _ := os.ReadDir(dir)
	name := ""
	for _, e := range entries {
		if !e.Type().IsRegular() || filepath.Ext(e.Name()) != ".go" {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, e.Name()), nil, parser.PackageClauseOnly)
		if err != nil {
			continue
		}
		if !strings.HasSuffix(e.Name(), "_test.go") {
			return f.Name.Name
		}
		name = strings.TrimSuffix(f.Name.Name, "_test")
	}
	return name
}

// wholeFileHint, var olan bir dosyanın tamamını yeniden gönderen modele
// yalnızca değişen satırları gösterir. Gerçek denemede qwen3:8b dosyayı baştan
// yazmak için new_text'te bütün dosyayı, old_text'te ilk satırı gönderdi.
func wholeFileHint(args editArgs, content string) string {
	lines := strings.Split(strings.TrimRight(strings.ReplaceAll(content, "\r\n", "\n"), " \t\n"), "\n")
	want := trimBlankLines(textLines(args.NewText))
	from, end := 0, len(lines)
	for from < min(end, len(want)) && sameLine(lines[from], want[from]) {
		from++
	}
	for k := len(want); end > from && k > from && sameLine(lines[end-1], want[k-1]); k-- {
		end--
	}
	if from == end && len(lines) == len(want) {
		return "new_text is a whole file, and " + args.Path + " already has exactly this content"
	}
	// Araya eklenen satırlar için bir komşu, yinelenen satırlar için de
	// old_text'i tek yere uyduracak kadarı gösterilir.
	for i := range lines {
		lines[i] = ExpandIndent(lines[i])
	}
	text := strings.Join(lines, "\n")
	for from == end || strings.Count(text, strings.Join(lines[from:end], "\n")) > 1 {
		if from > 0 {
			from--
		} else {
			end++
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "new_text is a whole file, but %s already exists. Do not send the whole file again; only lines %d-%d of it change", args.Path, from+1, end)
	if end-from > maxHintLines {
		b.WriteString(". Change them in smaller parts")
		return b.String()
	}
	b.WriteString(". Send these lines, quoted here with indentation shown as read_file shows it, as old_text, and only their new form as new_text:")
	writeHintLines(&b, lines, from, end)
	return b.String()
}

// topDeclRe, en dış düzeydeki bir Go fonksiyon ya da tip tanımının başıdır.
var topDeclRe = regexp.MustCompile(`(?m)^(?:func[ \t]+(?:\([^)\n]*\)[ \t]*)?|type[ \t]+)\w+`)

// repeatedDecl, düzenlemeyle gelen bir tanımın dosyanın kalanında da
// bulunduğunu söyler. init birden çok kez tanımlanabilir.
func (p editPlan) repeatedDecl() bool {
	for _, d := range topDeclRe.FindAllString(p.added, -1) {
		same := func(text string) (n int) {
			for _, o := range topDeclRe.FindAllString(text, -1) {
				if o == d {
					n++
				}
			}
			return n
		}
		if d != "func init" && same(p.updated) > same(p.added) {
			return true
		}
	}
	return false
}

// strayOldText, append ile gelen old_text'in yalnızca ekleme yerini tarif
// ettiğini söyler: new_text yeni bir tanımdır ve old_text'ten hiçbir şey
// içermez. Ölçümde qwen3:8b append'e rağmen old_text'e dosyanın son
// satırlarını yazdı. Tanım içeren bir old_text değiştirme isteği olabilir.
func strayOldText(args editArgs) bool {
	added := textLines(args.NewText)
	if !slices.ContainsFunc(added, declRe.MatchString) {
		return false
	}
	return !slices.ContainsFunc(textLines(args.OldText), func(l string) bool {
		l = strings.TrimSpace(l)
		return declRe.MatchString(l) || len(l) > 2 && slices.ContainsFunc(added, func(a string) bool { return strings.TrimSpace(a) == l })
	}) && !strings.HasPrefix(strings.TrimSpace(args.NewText), strings.TrimSpace(args.OldText))
}

// appendText, new_text'i var olan dosyanın sonuna ekler. Bir tanımdan önce boş
// satır bırakır. Metin dosyada zaten varsa reddeder: old_text olmadığı için
// yinelenen bir çağrı aynı kodu ikinci kez eklerdi.
func (p *editPlan) appendText(content string) error {
	eol := "\n"
	if strings.Contains(content, "\r\n") {
		eol = "\r\n"
	}
	old := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	text := strings.TrimRight(strings.ReplaceAll(p.args.NewText, "\r\n", "\n"), " \t\n")
	if strings.EqualFold(filepath.Ext(p.path), ".go") {
		text = dedent(text) // Go dosyasının sonu hep en dış düzeydir
	}
	text = reindent(text, tabStyle(p.path, nil, old), false)
	add := strings.Split(text, "\n")
	want := trimBlankLines(add)
	at := matchIndented(old, want)
	last := len(trimBlankLines(old))
	if len(at) > 0 && (len(want) > 1 || strings.TrimSpace(old[last-1]) == strings.TrimSpace(want[0])) {
		return fmt.Errorf("INVALID_ARGS: %s already contains this text at line %d; nothing was added", p.args.Path, at[0].at+1)
	}
	sep := ""
	if content != "" && !strings.HasSuffix(content, "\n") {
		sep = eol
	}
	blank := len(old) > 1 && strings.TrimSpace(old[len(old)-1]) == "" && strings.TrimSpace(old[len(old)-2]) == ""
	if slices.ContainsFunc(want, func(l string) bool {
		return l != "" && l[0] != ' ' && l[0] != '\t' && declRe.MatchString(l)
	}) {
		if add = want; !blank {
			add = append([]string{""}, want...)
		}
	}
	p.added = strings.Join(add, eol) + eol
	p.updated = content + sep + p.added
	return nil
}

// msgEscaped, satır sonu yerine "\n" karakterleri yazan modele gösterilir.
const msgEscaped = `it contains the two characters \ and n instead of line breaks. Send real line breaks (in the JSON arguments write \n, not \\n)`

// unescaper, bir kez fazla kaçışlanmış metni bir düzey çözer.
var unescaper = strings.NewReplacer(`\\`, `\`, `\n`, "\n", `\t`, "\t", `\r`, "\r", `\"`, `"`)

// escapedLines, metnin hiç gerçek satır sonu içermeyip "\n" karakterleri
// içerdiğini söyler.
func escapedLines(s string) bool { return !strings.Contains(s, "\n") && strings.Contains(s, `\n`) }

// unescapeArgs, satır sonları kaçışlı yazılmış bir düzenlemeyi çözer. Gerçek
// denemede qwen3 modelleri old_text ve new_text'i böyle yazdı ve aynı dosyada
// dört kez takıldı. Metinde kaçışsız bir tırnak varsa ok false'tur: oradaki
// "\n" satır sonu değil, koddaki bir dizginin parçası olabilir.
func unescapeArgs(a editArgs) (dec editArgs, ok bool) {
	for _, s := range []*string{&a.OldText, &a.NewText} {
		if !strings.Contains(*s, `\`) || strings.Contains(*s, "\n") {
			continue // gerçek satır sonlarıyla ya da kaçışsız yazılmış
		}
		if strings.ContainsAny(strings.ReplaceAll(*s, `\"`, ""), "\"'`") {
			return a, false
		}
		*s = unescaper.Replace(*s)
	}
	return a, true
}

func (t *EditFileTool) realRoot() string {
	if r, err := filepath.EvalSymlinks(t.Root); err == nil {
		return r
	}
	return t.Root
}

// createFile, yeni dosyayı ve eksik üst klasörlerini oluşturur. O arada aynı
// adla bir dosya ya da sembolik link oluştuysa üzerine yazmaz.
func createFile(path, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = f.WriteString(content)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(path)
	}
	return err
}

// writeAtomic, içeriği aynı dizinde geçici bir dosyaya yazıp rename ile
// yerine koyar; yarım yazılmış dosya kalmaz. O arada dosyanın içeriği before'dan
// farklılaştıysa yazmaz.
func writeAtomic(path, before string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".agentd-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func(err error) error {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return cleanup(err)
	}
	if err := tmp.Chmod(perm); err != nil {
		return cleanup(err)
	}
	if err := tmp.Sync(); err != nil {
		return cleanup(err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := unchanged(path, before); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}

func lineCount(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(strings.TrimSuffix(s, "\n"), "\n") + 1
}

func preview(oldText, newText string) string {
	var b strings.Builder
	writeSide(&b, "-", oldText)
	writeSide(&b, "+", newText)
	return b.String()
}

func writeSide(b *strings.Builder, prefix, text string) {
	if text == "" {
		return
	}
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	for i, l := range lines {
		if i == maxPreviewLines {
			fmt.Fprintf(b, "%s … (%d satır daha)\n", prefix, len(lines)-maxPreviewLines)
			break
		}
		fmt.Fprintf(b, "%s %s\n", prefix, l)
	}
}

// maxHintLines, girinti ipucunda gösterilecek en fazla satırdır.
const maxHintLines = 30

// mismatchHint, old_text dosyada bulunamadığında modele nedenini gösterir.
func mismatchHint(content, old string) string {
	if h := whitespaceHint(content, old); h != "" {
		return h
	}
	return divergenceHint(content, old)
}

// divergenceHint, old_text ile dosyanın en uzun ortak bölümünü bulur ve
// ayrıldıkları satırı dosyadaki gerçek satırlarla birlikte gösterir. Gerçek
// denemelerde model iki fonksiyonun arasındaki yorum satırını ya da "package"
// ile fonksiyon arasındaki her şeyi atlayıp aynı hatayı tekrarladı. Hiçbir
// satır uymuyorsa yalnızca kısa bir dosyanın tamamı gösterilir. old_text'teki
// fonksiyon dosyada var ama ortak bölüm onun içinde değilse fonksiyonun gerçek
// hali gösterilir: ölçümde modeller dosyayı okumadan gövdeyi tahmin etti.
func divergenceHint(content, old string) string {
	want := trimBlankLines(strings.Split(old, "\n"))
	if len(want) == 0 {
		return ""
	}
	lines := strings.Split(strings.TrimSuffix(content, "\n"), "\n")
	first, from, n := longestCommonRun(lines, want)
	quoted := func(l string) string { return fmt.Sprintf("%q", clip(strings.TrimSpace(l))) }

	if at, stop, name := declaration(lines, want); name != "" && (n == 0 || first+n <= at || first >= stop) {
		var b strings.Builder
		fmt.Fprintf(&b, ". old_text is not what the file contains, but %s is at line %d. Copy old_text from the real lines, quoted here, with indentation shown as read_file shows it:", name, at+1)
		writeHintLines(&b, lines, at, min(stop, at+maxHintLines))
		return b.String()
	}

	var b strings.Builder
	end := min(len(lines), first+len(want)+2)
	switch {
	case n == 0 && len(lines) > maxHintLines:
		return ""
	case n == 0:
		end = len(lines)
		fmt.Fprintf(&b, ". No line of old_text, which starts with %s, is in the file", quoted(want[0]))
	case from > 0:
		end = first + n
		fmt.Fprintf(&b, ". Only lines %d-%d of old_text match, at lines %d-%d of the file; the line before them is %s in old_text but %s in the file. To change those lines, use only them as old_text",
			from+1, from+n, first+1, first+n, quoted(want[from-1]), lineBefore(lines, first, quoted))
	case first+n == len(lines):
		fmt.Fprintf(&b, ". old_text matches from line %d to the end of the file, but then continues with %s", first+1, quoted(want[n]))
	default:
		fmt.Fprintf(&b, ". old_text matches from line %d, but line %d of the file is %s where old_text has %s",
			first+1, first+n+1, quoted(lines[first+n]), quoted(want[n]))
	}
	if end-first > maxHintLines {
		b.WriteString("; replace a smaller part of the file")
		return b.String()
	}
	b.WriteString(". The file has these lines, quoted, with indentation shown as read_file shows it:")
	writeHintLines(&b, lines, first, end)
	return b.String()
}

// declRe, bir fonksiyon ya da tip tanımının satırıdır (Go, Python, JS/TS, Rust).
var declRe = regexp.MustCompile(`^\s*(?:(?:export|default|async|pub|public|static)\s+)*(?:func|def|function|class|type|fn)\s+(?:\([^)]*\)\s*)?(\w+)`)

// declaration, old_text'in ilk tanımının dosyadaki yerini [at, stop) döner.
// Aynı adda birden çok tanım varsa hangisinin istendiği bilinmez: name "".
func declaration(lines, want []string) (at, stop int, name string) {
	for _, w := range want {
		if m := declRe.FindStringSubmatch(w); m != nil {
			name = m[1]
			break
		}
	}
	if name == "" {
		return 0, 0, ""
	}
	at = -1
	for i, l := range lines {
		if m := declRe.FindStringSubmatch(l); m != nil && m[1] == name {
			if at >= 0 {
				return 0, 0, ""
			}
			at = i
		}
	}
	if at < 0 {
		return 0, 0, ""
	}
	// Tanım, kendi girintisindeki ilk dolu satırda biter; o satır bir kapanış
	// ayracıysa tanıma dahildir.
	depth := func(l string) int { indent, _ := splitIndent(l); return indentWidth(indent) }
	stop = at + 1
	for i := at + 1; i < len(lines); i++ {
		l := strings.TrimSpace(lines[i])
		if l == "" {
			continue
		}
		if depth(lines[i]) <= depth(lines[at]) {
			if strings.ContainsRune("})", rune(l[0])) {
				stop = i + 1
			}
			break
		}
		stop = i + 1
	}
	return at, stop, name
}

func lineBefore(lines []string, i int, quoted func(string) string) string {
	if i == 0 {
		return "missing (start of file)"
	}
	return quoted(lines[i-1])
}

// longestCommonRun, boşluk farkları dışında aynı olan en uzun ardışık bölümü
// döner: dosyada first, old_text'te from satırından başlayan n satır. Boş
// satırlar ve "}" gibi her yerde geçen kısa satırlar uzunluğa sayılmaz.
func longestCommonRun(lines, want []string) (first, from, n int) {
	best := 0
	for i := range lines {
		for j := range want {
			weight, k := 0, 0
			for i+k < len(lines) && j+k < len(want) {
				l := strings.TrimSpace(lines[i+k])
				if l != strings.TrimSpace(want[j+k]) {
					break
				}
				if len(l) > 2 {
					weight++
				}
				k++
			}
			if weight > best {
				best, first, from, n = weight, i, j, k
			}
		}
	}
	return first, from, n
}

// writeHintLines, dosyanın [from, to) satırlarını read_file girintisiyle yazar.
func writeHintLines(b *strings.Builder, lines []string, from, to int) {
	for i := from; i < to; i++ {
		fmt.Fprintf(b, "\n%4d | %q", i+1, clip(ExpandIndent(strings.TrimRight(lines[i], "\r"))))
	}
}

// clip, ipucuna girecek satırı makul bir uzunlukta tutar.
func clip(s string) string {
	const limit = 300
	if len(s) > limit {
		return strings.ToValidUTF8(s[:limit], "") + " …"
	}
	return s
}

// trimBlankLines, baştaki ve sondaki boş satırları atar.
func trimBlankLines(lines []string) []string {
	for len(lines) > 0 && strings.TrimSpace(lines[0]) == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// whitespaceHint, old_text yalnızca boşluklarda (girinti, satır sonu boşluğu,
// \r) farklı olarak dosyada geçiyorsa bunu ve dosyadaki gerçek satırları
// gösteren bir ipucu döner. Gerçek bir modelle denemede model tek tab yerine
// iki tab yazdı ve dosyayı yeniden okuyup aynı hatayı tekrarladı. Girinti
// genişliği aynıysa prepare zaten eşleştirir; bu ipucu genişlik farklıyken
// (ör. fazladan bir girinti düzeyi) devreye girer. Satırlar read_file'daki
// gibi (tablar boşluk) ve %q ile gösterilir; tahmin edilen düzenleme
// kendiliğinden uygulanmaz.
func whitespaceHint(content, old string) string {
	want := trimBlankLines(strings.Split(strings.ReplaceAll(old, "\r\n", "\n"), "\n"))
	if len(want) == 0 {
		return ""
	}
	lines := strings.Split(content, "\n")
	var matches []int
	for i := 0; i+len(want) <= len(lines); i++ {
		ok := true
		for j, w := range want {
			if strings.TrimSpace(lines[i+j]) != strings.TrimSpace(w) {
				ok = false
				break
			}
		}
		if ok {
			matches = append(matches, i)
		}
	}
	switch {
	case len(matches) == 0:
		return ""
	case len(matches) > 1:
		return fmt.Sprintf(". Ignoring whitespace it matches %d places; include more surrounding lines", len(matches))
	}
	first := matches[0]
	var b strings.Builder
	fmt.Fprintf(&b, ". It matches lines %d-%d except for whitespace (indentation); ", first+1, first+len(want))
	if len(want) > maxHintLines {
		b.WriteString("read those lines and copy their exact indentation")
		return b.String()
	}
	b.WriteString("the lines in the file, quoted, with indentation shown as read_file shows it, are:")
	writeHintLines(&b, lines, first, first+len(want))
	return b.String()
}
