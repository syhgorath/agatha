package fs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	staleFile = "package a\n\nfunc F(x int) int {\n\ty := x + 1\n\treturn y\n}\n\nfunc G() int { return 1 }\n"
	staleF    = "func F(x int) int {\n\ty := x + 1\n\treturn y\n}"
	staleNewF = "func F(x int) int {\n\ty := x + 3\n\treturn y\n}"
	staleHead = "func F(x int) int {\n\ty := x + 1" // yeni metin bütün işlev olunca işlevin tamamı değişir
)

// staleCase, modelin okuduğu dosyayı, onu paylaşan iki aracı kurar.
func staleCase(t *testing.T) (file string, read *ReadFileTool, edit *EditFileTool) {
	t.Helper()
	root := t.TempDir()
	file = filepath.Join(root, "a.go")
	write(t, file, staleFile)
	seen := &Seen{}
	return file, &ReadFileTool{Root: root, Seen: seen}, &EditFileTool{Root: root, Seen: seen}
}

func readA(t *testing.T, read *ReadFileTool) {
	t.Helper()
	if _, err := read.Execute(context.Background(), `{"path":"a.go","start_line":1,"end_line":2}`); err != nil {
		t.Fatal(err)
	}
}

func userEdits(t *testing.T, file string) {
	t.Helper()
	b, _ := os.ReadFile(file)
	write(t, file, strings.Replace(string(b), "\treturn y\n", "\ty *= 2 // kullanıcı\n\treturn y\n", 1))
}

func keepsUser(t *testing.T, file string) {
	t.Helper()
	if b, _ := os.ReadFile(file); !strings.Contains(string(b), "kullanıcı") {
		t.Errorf("the user's line was lost:\n%s", b)
	}
}

// Model dosyayı okuduktan sonra kullanıcı işlevi değiştirdi: işlevin tamamını
// değiştirecek düzenleme uygulanmaz, model güncel satırlara yönlendirilir.
func TestStaleFunctionIsNotReplaced(t *testing.T) {
	for _, old := range []string{staleF, staleHead} {
		file, read, edit := staleCase(t)
		readA(t, read)
		userEdits(t, file)
		args := editArgsJSON("a.go", old, staleNewF)
		if a := edit.Assess(args); a.Err == nil || !strings.Contains(a.Err.Error(), msgStale) {
			t.Errorf("assess = %v", a.Err)
		}
		if _, err := edit.Execute(context.Background(), args); err == nil {
			t.Error("the edit was applied")
		}
		keepsUser(t, file)

		readA(t, read) // yeniden okuyunca aynı yol yine açıktır
		if _, err := edit.Execute(context.Background(), args); err != nil {
			t.Errorf("after reading again: %v", err)
		}
	}
}

// Kullanıcı dosyayı onay beklerken değiştirdi: kartta gösterilmeyen satır
// silinmez. Dosya hiç okunmamış olsa da geçerlidir.
func TestChangeDuringApprovalIsKept(t *testing.T) {
	for _, old := range []string{staleF, staleHead} {
		file, _, edit := staleCase(t)
		args := editArgsJSON("a.go", old, staleNewF)
		if a := edit.Assess(args); a.Err != nil {
			t.Fatal(a.Err)
		}
		userEdits(t, file)
		if _, err := edit.Execute(context.Background(), args); !errors.Is(err, errChanged) {
			t.Errorf("err = %v", err)
		}
		keepsUser(t, file)
	}

	// Onaylanan ekleme, silinmiş dosyayı yeniden oluşturmaz.
	file, _, edit := staleCase(t)
	args := `{"path":"a.go","old_text":"","new_text":"package a\n\nfunc H() {}\n"}`
	os.Remove(file)
	if a := edit.Assess(args); a.Err != nil {
		t.Fatal(a.Err)
	}
	write(t, file, "")
	if _, err := edit.Execute(context.Background(), args); !errors.Is(err, errChanged) {
		t.Errorf("a file that appeared meanwhile: %v", err)
	}
}

// Başka satırlardaki değişiklik küçük düzenlemeyi engellemez ve korunur.
func TestChangeElsewhereDoesNotBlock(t *testing.T) {
	file, read, edit := staleCase(t)
	readA(t, read)
	args := editArgsJSON("a.go", "return 1", "return 2")
	edit.Assess(args)
	userEdits(t, file)
	if _, err := edit.Execute(context.Background(), args); err != nil {
		t.Fatal(err)
	}
	keepsUser(t, file)
	// Model kullanıcının satırını hâlâ görmedi: kendi düzenlemesi bunu örtmez.
	if a := edit.Assess(editArgsJSON("a.go", staleF, staleNewF)); a.Err == nil {
		t.Error("the model's own edit hid the user's change")
	}
}

// Modelin kendi düzenlemesi dosyayı bayatlatmaz; okunmamış dosya da bayat
// değildir. Sürdürülen oturumda ise okunmamış dosyaya güvenilmez.
func TestOwnEditsAreNotStale(t *testing.T) {
	_, read, edit := staleCase(t)
	readA(t, read)
	ctx := context.Background()
	if _, err := edit.Execute(ctx, editArgsJSON("a.go", "y := x + 1", "y := x + 2")); err != nil {
		t.Fatal(err)
	}
	if _, err := edit.Execute(ctx, editArgsJSON("a.go", staleF, staleNewF)); err != nil {
		t.Errorf("after the model's own edit: %v", err)
	}

	_, _, edit = staleCase(t)
	if a := edit.Assess(editArgsJSON("a.go", staleHead, staleNewF)); a.Err != nil {
		t.Errorf("unread file: %v", a.Err)
	}
	edit.Seen.Resumed()
	if a := edit.Assess(editArgsJSON("a.go", staleHead, staleNewF)); a.Err == nil {
		t.Error("resumed session trusted a file it has not read")
	}
	if _, err := edit.Execute(ctx, `{"path":"b.go","old_text":"","new_text":"package a\n\nfunc B() int {\n\treturn 1\n}\n"}`); err != nil {
		t.Fatal(err)
	}
	if a := edit.Assess(editArgsJSON("b.go", "func B() int {\n\treturn 5\n}", "func B() int {\n\treturn 2\n}")); a.Err != nil {
		t.Errorf("file the model created: %v", a.Err)
	}
}

func TestWriteAtomicKeepsALateChange(t *testing.T) {
	file := filepath.Join(t.TempDir(), "a.txt")
	write(t, file, "kullanıcı")
	if err := writeAtomic(file, "eski", []byte("yeni"), 0o644); !errors.Is(err, errChanged) {
		t.Errorf("err = %v", err)
	}
	keepsUser(t, file)
	if entries, _ := os.ReadDir(filepath.Dir(file)); len(entries) != 1 {
		t.Errorf("temp file left behind: %v", entries)
	}
}
