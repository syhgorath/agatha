package fs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestResolveInRoot(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	write(t, filepath.Join(root, "a.txt"), "x")
	write(t, filepath.Join(root, "sub", "b.txt"), "y")
	write(t, filepath.Join(outside, "secret"), "s")
	mustSymlink(t, filepath.Join(outside, "secret"), filepath.Join(root, "escape"))
	mustSymlink(t, outside, filepath.Join(root, "escapedir"))
	mustSymlink(t, filepath.Join(root, "a.txt"), filepath.Join(root, "inside"))

	allowed := []string{"a.txt", ".", "sub/b.txt", "sub/../a.txt", "inside", filepath.Join(root, "a.txt")}
	for _, p := range allowed {
		if _, err := ResolveInRoot(root, p); err != nil {
			t.Errorf("ResolveInRoot(%q) should be allowed: %v", p, err)
		}
	}

	denied := []string{"..", "../../etc/passwd", "escape", "escapedir/secret", filepath.Join(outside, "secret"), "/etc/hosts"}
	for _, p := range denied {
		_, err := ResolveInRoot(root, p)
		if !errors.Is(err, ErrOutsideRoot) {
			t.Errorf("ResolveInRoot(%q) = %v, want ErrOutsideRoot", p, err)
		}
	}

	// Root dışındaki var olmayan yollar da PERMISSION_DENIED olmalı: aksi halde
	// "bulunamadı" yanıtı root dışındaki dosyaların varlığını sızdırır.
	for _, p := range []string{"../no-such-file", filepath.Join(outside, "no-such-file")} {
		if _, err := ResolveInRoot(root, p); !errors.Is(err, ErrOutsideRoot) {
			t.Errorf("ResolveInRoot(%q) = %v, want ErrOutsideRoot", p, err)
		}
	}

	_, err := ResolveInRoot(root, "sub/missing.txt")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing file: %v, want ErrNotFound", err)
	}
	if strings.Contains(err.Error(), root) || strings.Contains(err.Error(), "/private/") {
		t.Errorf("error leaks host path: %v", err)
	}
}

func mustSymlink(t *testing.T, oldname, newname string) {
	t.Helper()
	if err := os.Symlink(oldname, newname); err != nil {
		t.Skipf("symlink not supported: %v", err)
	}
}

func TestReadFile(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "f.txt"), "one\ntwo\nthree")
	write(t, filepath.Join(root, "bin.dat"), "ab\x00cd")
	tool := &ReadFileTool{Root: root}
	ctx := context.Background()

	cases := []struct {
		name, args, want string
		wantErr          string
	}{
		{"whole file without trailing newline", `{"path":"f.txt"}`, "   1 | one\n   2 | two\n   3 | three\n(toplam 3 satır)\n", ""},
		{"a range of a short file shows all of it", `{"path":"f.txt","start_line":2,"end_line":3}`, "   1 | one\n   2 | two\n   3 | three\n(toplam 3 satır)\n", ""},
		{"start only", `{"path":"f.txt","start_line":3}`, "   1 | one\n   2 | two\n   3 | three\n(toplam 3 satır)\n", ""},
		{"binary", `{"path":"bin.dat"}`, "(bin.dat ikili bir dosya; içeriği gösterilmedi, boyut 5 bayt)\n", ""},
		{"bad json", `{"path":`, "", "INVALID_ARGS"},
		{"missing path", `{}`, "", "INVALID_ARGS"},
		{"end before start", `{"path":"f.txt","start_line":3,"end_line":1}`, "   1 | one\n   2 | two\n   3 | three\n(toplam 3 satır)\n", ""},
		{"negative", `{"path":"f.txt","start_line":-1}`, "", "INVALID_ARGS"},
		{"directory", `{"path":"."}`, "", "INVALID_ARGS"},
		{"escape", `{"path":"../x"}`, "", "PERMISSION_DENIED"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := tool.Execute(ctx, c.args)
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("err = %v, want %s", err, c.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestReadFileLimitsLargeFiles(t *testing.T) {
	root := t.TempDir()
	var b strings.Builder
	for i := 0; i < MaxReadLines+5; i++ {
		b.WriteString("line\n")
	}
	b.WriteString(strings.Repeat("x", MaxLineBytes+10) + "\n")
	write(t, filepath.Join(root, "big.txt"), b.String())
	tool := &ReadFileTool{Root: root}

	got, err := tool.Execute(context.Background(), `{"path":"big.txt"}`)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(got, " | "); n != MaxReadLines {
		t.Fatalf("returned %d lines, want %d", n, MaxReadLines)
	}
	if want := fmt.Sprintf("toplam %d satır; 1-%d gösterildi, devamı için start_line=%d", MaxReadLines+6, MaxReadLines, MaxReadLines+1); !strings.Contains(got, want) {
		t.Fatalf("missing limit notice: %q", got[len(got)-120:])
	}

	last := MaxReadLines + 6
	got, err = tool.Execute(context.Background(), fmt.Sprintf(`{"path":"big.txt","start_line":%d,"end_line":%d}`, last, last))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "…(satır kırpıldı)") {
		t.Fatalf("long line not truncated: %q", got)
	}
}

func TestListDir(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "go.mod"), "module x")
	write(t, filepath.Join(root, "internal", "a.go"), "package a")
	if err := os.Mkdir(filepath.Join(root, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	tool := &ListDirTool{Root: root}
	ctx := context.Background()

	for _, args := range []string{`{}`, ``, `{"path":"."}`} {
		got, err := tool.Execute(ctx, args)
		if err != nil {
			t.Fatal(err)
		}
		if want := "empty/\ngo.mod\ninternal/\n"; got != want {
			t.Fatalf("args %q: got %q, want %q", args, got, want)
		}
	}
	if got, _ := tool.Execute(ctx, `{"path":"empty"}`); got != "(boş dizin)\n" {
		t.Fatalf("empty dir: %q", got)
	}
	if _, err := tool.Execute(ctx, `{"path":".."}`); !errors.Is(err, ErrOutsideRoot) {
		t.Fatalf("escape: %v", err)
	}
}
