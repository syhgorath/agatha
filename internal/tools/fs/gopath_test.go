package fs

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPackagePath(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	write(t, filepath.Join(root, "go.mod"), "// not\nmodule example.com/uzun // x\n\ngo 1.26\n")
	write(t, filepath.Join(root, "aralik", "aralik.go"), "package aralik\n")
	write(t, filepath.Join(outside, "gizli.go"), "s")
	mustSymlink(t, outside, filepath.Join(root, "dis"))
	for p, want := range map[string]string{
		"example.com/uzun/aralik/aralik.go":   "aralik/aralik.go",
		"./example.com/uzun/aralik/":          "aralik",
		"example.com/uzun":                    ".",
		"example.com/uzun/aralik/yeni.go":     "aralik/yeni.go", // yeni dosya, klasörü var
		"example.com/uzun/yok/yeni.go":        "",
		"example.com/uzun/yeni.go":            "", // yeni bir klasör de olabilir
		"example.com/uzunca/aralik/aralik.go": "",
		"example.com/uzunaralik/aralik.go":    "", // başka bir ad
		"example.com/uzun/dis/gizli.go":       "", // root dışına çıkar
		"example.com/uzun/../../../aralik":    "",
		"aralik/aralik.go":                    "",
		"/example.com/uzun/aralik":            "",
		"example.com/uzun/aralik/aralik.go/x": "",
	} {
		if got, ok := PackagePath(root, p); ok != (want != "") || ok && got != want {
			t.Errorf("%s: %q %v, want %q", p, got, ok, want)
		}
	}
	// O adda gerçek bir klasör varsa yol olduğu gibi kalır.
	if err := os.MkdirAll(filepath.Join(root, "example.com", "uzun"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, ok := PackagePath(root, "example.com/uzun/aralik/aralik.go"); ok {
		t.Errorf("an existing directory was ignored: %q", got)
	}
	if _, ok := PackagePath(outside, "uzun/x"); ok {
		t.Error("no go.mod")
	}
}
