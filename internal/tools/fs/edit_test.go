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
		{"empty old_text", editArgsJSON("dup.txt", "", "b"), "INVALID_ARGS: old_text is required"},
		{"identical", editArgsJSON("dup.txt", "x", "x"), "identical"},
		{"not found", editArgsJSON("dup.txt", "zzz", "y"), "not found"},
		{"ambiguous", editArgsJSON("dup.txt", "x", "y"), "occurs 2 times"},
		{"missing file", editArgsJSON("nope.txt", "x", "y"), "NOT_FOUND"},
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
