package fs

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/security"
)

// maxPreviewLines, onay kartındaki diff önizlemesinin taraf başına en fazla satırıdır.
const maxPreviewLines = 20

// EditFileTool, bir dosyada tam olarak bir kez geçen metin bloğunu yenisiyle
// değiştirir. Dosyayı değiştirdiği için her çağrı kullanıcı onayı gerektirir.
type EditFileTool struct {
	Root string
}

type editArgs struct {
	Path    string `json:"path"`
	OldText string `json:"old_text"`
	NewText string `json:"new_text"`
}

func (t *EditFileTool) Definition() llm.ToolDef {
	return llm.ToolDef{
		Type: "function",
		Function: llm.FunctionDef{
			Name: "edit_file",
			Description: "Replace one exact block of text in a workspace file. old_text must appear exactly once in the file; " +
				"include enough surrounding lines to make it unique. Every edit needs the user's approval.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":     map[string]any{"type": "string", "description": "File path relative to the workspace root"},
					"old_text": map[string]any{"type": "string", "description": "Exact existing text to replace (must occur exactly once)"},
					"new_text": map[string]any{"type": "string", "description": "Replacement text"},
				},
				"required": []string{"path", "old_text", "new_text"},
			},
		},
	}
}

// Assess, düzenlemeyi diske dokunmadan doğrular ve onay kartını hazırlar.
// Geçersiz bir düzenleme kullanıcıya sorulmadan modele hata olarak döner.
func (t *EditFileTool) Assess(argsJSON string) security.Assessment {
	args, path, _, err := t.prepare(argsJSON)
	if err != nil {
		return security.Assessment{Decision: security.PolicyRequiresApproval, Err: err}
	}
	rel, _ := filepath.Rel(t.realRoot(), path)
	added, removed := lineCount(args.NewText), lineCount(args.OldText)
	return security.Assessment{
		Decision:      security.PolicyRequiresApproval,
		Transactional: true,
		Risk:          security.RiskMedium,
		Summary:       fmt.Sprintf("edit_file %s (+%d, -%d)", filepath.ToSlash(rel), added, removed),
		Detail:        preview(args.OldText, args.NewText),
	}
}

func (t *EditFileTool) Execute(_ context.Context, argsJSON string) (string, error) {
	args, path, content, err := t.prepare(argsJSON)
	if err != nil {
		return "", err
	}

	info, err := os.Stat(path)
	if err != nil {
		return "", pathError(args.Path, err)
	}
	updated := strings.Replace(content, args.OldText, args.NewText, 1)
	if err := writeAtomic(path, []byte(updated), info.Mode().Perm()); err != nil {
		return "", pathError(args.Path, err)
	}
	return fmt.Sprintf("%s güncellendi (+%d, -%d satır).\n", args.Path, lineCount(args.NewText), lineCount(args.OldText)), nil
}

// prepare, argümanları ayrıştırır, yolu jail'e hapseder ve old_text'in
// dosyada tam olarak bir kez geçtiğini doğrular.
func (t *EditFileTool) prepare(argsJSON string) (editArgs, string, string, error) {
	var args editArgs
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return args, "", "", fmt.Errorf("INVALID_ARGS: %w", err)
	}
	switch {
	case args.Path == "":
		return args, "", "", fmt.Errorf("INVALID_ARGS: path is required")
	case args.OldText == "":
		return args, "", "", fmt.Errorf("INVALID_ARGS: old_text is required")
	case args.OldText == args.NewText:
		return args, "", "", fmt.Errorf("INVALID_ARGS: old_text and new_text are identical")
	}

	path, err := ResolveInRoot(t.Root, args.Path)
	if err != nil {
		return args, "", "", err
	}
	info, err := os.Stat(path)
	if err != nil {
		return args, "", "", pathError(args.Path, err)
	}
	if info.IsDir() {
		return args, "", "", fmt.Errorf("INVALID_ARGS: %s is a directory", args.Path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return args, "", "", pathError(args.Path, err)
	}
	content := string(data)
	switch n := strings.Count(content, args.OldText); {
	case n == 0:
		return args, "", "", fmt.Errorf("INVALID_ARGS: old_text not found in %s; read the file again and copy the exact text%s", args.Path, whitespaceHint(content, args.OldText))
	case n > 1:
		return args, "", "", fmt.Errorf("INVALID_ARGS: old_text occurs %d times in %s; include more surrounding lines to make it unique", n, args.Path)
	}
	return args, path, content, nil
}

func (t *EditFileTool) realRoot() string {
	if r, err := filepath.EvalSymlinks(t.Root); err == nil {
		return r
	}
	return t.Root
}

// writeAtomic, içeriği aynı dizinde geçici bir dosyaya yazıp rename ile
// yerine koyar; yarım yazılmış dosya kalmaz.
func writeAtomic(path string, data []byte, perm os.FileMode) error {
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

// whitespaceHint, old_text yalnızca boşluklarda (girinti, satır sonu boşluğu,
// \r) farklı olarak dosyada geçiyorsa bunu ve dosyadaki gerçek satırları
// gösteren bir ipucu döner. Gerçek bir modelle denemede model tek tab yerine
// iki tab yazdı ve dosyayı yeniden okuyup aynı hatayı tekrarladı; tablar
// okunan çıktıda görünmediği için satırlar %q ile (\t açıkça) gösterilir.
// Düzenleme kendiliğinden uygulanmaz: onay kartındaki fark, dosyaya yazılacak
// olanın tam kendisi olmalıdır.
func whitespaceHint(content, old string) string {
	want := strings.Split(strings.ReplaceAll(old, "\r\n", "\n"), "\n")
	for len(want) > 0 && strings.TrimSpace(want[0]) == "" {
		want = want[1:]
	}
	for len(want) > 0 && strings.TrimSpace(want[len(want)-1]) == "" {
		want = want[:len(want)-1]
	}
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
	b.WriteString("the exact lines in the file, quoted (\\t is a tab), are:")
	for j := range want {
		fmt.Fprintf(&b, "\n%4d | %q", first+j+1, strings.TrimRight(lines[first+j], "\r"))
	}
	return b.String()
}
