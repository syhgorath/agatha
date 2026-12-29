package fs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/syhgorath/agatha/internal/security"
)

func editArgsJSON(path, oldText, newText string) string {
	b, _ := json.Marshal(map[string]string{"path": path, "old_text": oldText, "new_text": newText})
	return string(b)
}

func TestEditFile(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "main.go")
	write(t, file, "package main\n\nfunc add(a, b int) int {\n\treturn a - b\n}\n")
	if err := os.Chmod(file, 0o640); err != nil {
		t.Fatal(err)
	}
	tool := &EditFileTool{Root: root}
	args := editArgsJSON("main.go", "\treturn a - b\n", "\t// toplama\n\treturn a + b\n")

	a := tool.Assess(args)
	if a.Err != nil || a.Decision != security.PolicyRequiresApproval || a.Risk != security.RiskMedium {
		t.Fatalf("assess = %+v", a)
	}
	if a.Summary != "edit_file main.go (+2, -1)" || !strings.Contains(a.Detail, "- \treturn a - b") || !strings.Contains(a.Detail, "+ \treturn a + b") {
		t.Fatalf("summary=%q detail=%q", a.Summary, a.Detail)
	}
	if got, _ := os.ReadFile(file); strings.Contains(string(got), "a + b") {
		t.Fatal("Assess must not modify the file")
	}

	out, err := tool.Execute(context.Background(), args)
	if err != nil || out != "main.go güncellendi (+2, -1 satır).\n" {
		t.Fatalf("out=%q err=%v", out, err)
	}
	got, _ := os.ReadFile(file)
	if string(got) != "package main\n\nfunc add(a, b int) int {\n\t// toplama\n\treturn a + b\n}\n" {
		t.Fatalf("content = %q", got)
	}
	if info, _ := os.Stat(file); info.Mode().Perm() != 0o640 {
		t.Fatalf("mode = %o, want 640", info.Mode().Perm())
	}
	entries, _ := os.ReadDir(root)
	if len(entries) != 1 {
		t.Fatalf("temp file left behind: %v", entries)
	}
}

func TestEditFileRejects(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	write(t, filepath.Join(root, "dup.txt"), "x\nx\n")
	write(t, filepath.Join(outside, "victim.txt"), "keep")
	mustSymlink(t, filepath.Join(outside, "victim.txt"), filepath.Join(root, "link.txt"))
	tool := &EditFileTool{Root: root}

	cases := []struct {
		name, args, want string
	}{
		{"bad json", `{`, "INVALID_ARGS"},
		{"no path", editArgsJSON("", "a", "b"), "INVALID_ARGS: path"},
		{"empty old_text", editArgsJSON("dup.txt", "", "b"), "already exists; old_text is required"},
		{"both empty", editArgsJSON("yeni.txt", "", ""), "both empty"},
		{"create directory", editArgsJSON("yeni/", "", "b"), "directory path"},
		{"identical", editArgsJSON("dup.txt", "x", "x"), "identical"},
		{"not found", editArgsJSON("dup.txt", "zzz", "y"), "not found"},
		{"ambiguous", editArgsJSON("dup.txt", "x", "y"), "occurs 2 times"},
		{"missing file", editArgsJSON("nope.txt", "x", "y"), "set old_text to an empty string"},
		{"directory", editArgsJSON(".", "x", "y"), "directory"},
		{"traversal", editArgsJSON("../victim.txt", "keep", "pwned"), "PERMISSION_DENIED"},
		{"symlink escape", editArgsJSON("link.txt", "keep", "pwned"), "PERMISSION_DENIED"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if a := tool.Assess(c.args); a.Err == nil || !strings.Contains(a.Err.Error(), c.want) {
				t.Fatalf("assess err = %v, want %q", a.Err, c.want)
			}
			if _, err := tool.Execute(context.Background(), c.args); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("execute err = %v, want %q", err, c.want)
			}
		})
	}
	if got, _ := os.ReadFile(filepath.Join(outside, "victim.txt")); string(got) != "keep" {
		t.Fatalf("file outside the workspace was modified: %q", got)
	}
	var target error = ErrOutsideRoot
	if _, err := tool.Execute(context.Background(), editArgsJSON("link.txt", "keep", "x")); !errors.Is(err, target) {
		t.Fatalf("symlink escape error = %v", err)
	}
}

func TestEditPreviewTruncates(t *testing.T) {
	long := strings.Repeat("line\n", maxPreviewLines+5)
	p := preview(long, "new\n")
	if !strings.Contains(p, "- … (5 satır daha)") || !strings.HasSuffix(p, "+ new\n") {
		t.Fatalf("preview = %q", p)
	}
}

func TestReadToolsNeedNoApproval(t *testing.T) {
	for _, a := range []security.Assessment{(&ReadFileTool{}).Assess(`{}`), (&ListDirTool{}).Assess(`{}`)} {
		if a.Decision != security.PolicyAllowed {
			t.Fatalf("read tool requires approval: %+v", a)
		}
	}
}

// .git içindeki dosyalar sonraki git komutlarına kod çalıştırtabilir (ör.
// core.fsmonitor); büyük/küçük harf ve sembolik link bunu aşamaz.
func TestEditFileRefusesGitInternals(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "sub", ".git"), 0o755)
	os.WriteFile(filepath.Join(root, "sub", ".git", "config"), []byte("eski"), 0o644)
	os.WriteFile(filepath.Join(root, ".git"), []byte("eski"), 0o644)
	os.WriteFile(filepath.Join(root, ".gitignore"), []byte("eski"), 0o644)
	os.Symlink(".git", filepath.Join(root, "link"))
	tool := &EditFileTool{Root: root}
	for path, ok := range map[string]bool{".git": false, "sub/.git/config": false, "link": false, ".gitignore": true} {
		as := tool.Assess(fmt.Sprintf(`{"path":%q,"old_text":"eski","new_text":"yeni"}`, path))
		if (as.Err == nil) != ok {
			t.Errorf("%s: err = %v", path, as.Err)
		}
	}
}

func TestEditFileCreates(t *testing.T) {
	root, ctx := t.TempDir(), context.Background()
	write(t, filepath.Join(root, "bos.txt"), "")
	tool := &EditFileTool{Root: root}
	args := editArgsJSON("yeni/ic/a.go", "", "package ic\n\nfunc F() {\n    return\n}\n")

	a := tool.Assess(args)
	if a.Err != nil || a.Decision != security.PolicyRequiresApproval || a.Summary != "edit_file yeni dosya yeni/ic/a.go (+5, -0)" ||
		!strings.Contains(a.Detail, "+ \treturn") || strings.Contains(a.Detail, "\n- ") {
		t.Fatalf("assess = %+v", a)
	}
	if _, err := os.Lstat(filepath.Join(root, "yeni")); err == nil {
		t.Fatal("Assess must not create anything")
	}
	if out, err := tool.Execute(ctx, args); err != nil || out != "yeni/ic/a.go oluşturuldu (+5 satır).\n" {
		t.Fatalf("out=%q err=%v", out, err)
	}
	got, _ := os.ReadFile(filepath.Join(root, "yeni/ic/a.go"))
	if string(got) != "package ic\n\nfunc F() {\n\treturn\n}\n" {
		t.Fatalf("content = %q", got)
	}
	// İkinci çağrı var olan içeriği ezmez.
	if _, err := tool.Execute(ctx, editArgsJSON("yeni/ic/a.go", "", "ezildi")); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("err = %v", err)
	}
	if _, err := tool.Execute(ctx, editArgsJSON("bos.txt", "", "dolu\n")); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(root, "bos.txt")); string(got) != "dolu\n" {
		t.Fatalf("empty file = %q", got)
	}
	// Onay beklerken aynı adla oluşan dosyanın üzerine yazılmaz.
	if err := createFile(filepath.Join(root, "bos.txt"), "ezildi"); err == nil {
		t.Fatal("an existing file was overwritten")
	}
}

// Yeni dosya da root dışına ya da .git içine yazılamaz; hedefi olmayan bir
// sembolik link "dosya yok" sayılmaz.
func TestEditFileCreateStaysInside(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	mustSymlink(t, outside, filepath.Join(root, "dis"))
	mustSymlink(t, filepath.Join(outside, "yok.txt"), filepath.Join(root, "kopuk"))
	mustSymlink(t, filepath.Join(outside, "yok"), filepath.Join(root, "kopukdizin"))
	os.MkdirAll(filepath.Join(root, ".git", "hooks"), 0o755)
	mustSymlink(t, ".git", filepath.Join(root, "g"))
	write(t, filepath.Join(root, "dosya"), "x")
	tool := &EditFileTool{Root: root}
	for path, want := range map[string]string{
		"../a.txt": "PERMISSION_DENIED", "dis/a.txt": "PERMISSION_DENIED", "dis/x/a.txt": "PERMISSION_DENIED",
		filepath.Join(outside, "a.txt"): "PERMISSION_DENIED", "kopuk": "NOT_FOUND", "kopukdizin/a.txt": "NOT_FOUND",
		".git/hooks/post-commit": ".git cannot", "g/hooks/pre-push": ".git cannot", "alt/.GIT/config": ".git cannot", "alt/.git": ".git cannot",
		"dosya/a.txt": "not a directory",
	} {
		if _, err := tool.Execute(context.Background(), editArgsJSON(path, "", "x")); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", path, err, want)
		}
	}
	if e, _ := os.ReadDir(outside); len(e) != 0 {
		t.Errorf("created outside the workspace: %v", e)
	}
	if _, err := os.Lstat(filepath.Join(root, "alt")); err == nil {
		t.Error("a rejected call created a directory")
	}
}

// Sürdürülen oturumda motor, geçmişteki düzenlemeyi yeniden değerlendirir; o
// sırada old_text artık dosyada yoktur ama çağrı yine bir düzenlemedir.
func TestAppliedEditIsStillAnEdit(t *testing.T) {
	root := t.TempDir()
	for _, f := range []string{"a.go", "a.md"} {
		if err := os.WriteFile(filepath.Join(root, f), []byte("yeni\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		as := (&EditFileTool{Root: root}).Assess(`{"path":"` + f + `","old_text":"eski","new_text":"yeni"}`)
		if as.Err == nil || !as.Transactional || as.Docs != (f == "a.md") {
			t.Errorf("%s: %+v", f, as)
		}
	}
}
