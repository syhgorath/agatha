package fs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// Ölçümde model klasörü atladı ya da dosya adını uydurdu ve doğru yolu bulmak
// için list_dir ile bir model çağrısı daha harcadı.
func TestReadOfAMissingFileShowsWhatIsThere(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	write(t, filepath.Join(outside, "gizli.go"), "s")
	for _, f := range []string{"aralik/aralik.go", "fiyat/fiyat.go", "fiyat/fiyat_test.go", "a/ortak.go", "b/ortak.go", ".git/config.go", "vendor/x/dis.go", "node_modules/y/dis.go"} {
		write(t, filepath.Join(root, f), "package x\n")
	}
	for i := range maxNearbyNames + 1 {
		write(t, filepath.Join(root, "cok", fmt.Sprintf("p%02d", i), "init.py"), "")
		write(t, filepath.Join(root, "dolu", fmt.Sprintf("f%02d.go", i)), "")
	}
	mustSymlink(t, outside, filepath.Join(root, "dis"))
	mustSymlink(t, filepath.Join(outside, "gizli.go"), filepath.Join(root, "fiyat", "gizli.go"))

	for p, want := range map[string]string{
		"aralik.go":             `; did you mean "aralik/aralik.go"?`,
		"uzun/aralik.go":        `; did you mean "aralik/aralik.go"?`,
		"uzun/aralik/aralik.go": `; did you mean "aralik/aralik.go"? Paths are relative to the workspace root`,
		"ortak.go":              `; files with this name: "a/ortak.go", "b/ortak.go"`,
		"fiyat/indirim.go":      `; files in that directory: "fiyat.go", "fiyat_test.go"`,
		"yok/yok.go":            ``,
		"yok.go":                ``,
		"config.go":             ``,
		"dis.go":                ``,
		"yok/gizli.go":          ``,
		"dis/yok.go":            ``,
		"init.py":               ``,
		"dolu/yok.go":           `"f19.go", …`,
	} {
		args, _ := json.Marshal(map[string]string{"path": p})
		_, err := (&ReadFileTool{Root: root}).Execute(context.Background(), string(args))
		if err == nil || strings.Contains(err.Error(), outside) || strings.Contains(err.Error(), root) {
			t.Errorf("%s: %v", p, err)
			continue
		}
		if p == "dis/yok.go" { // root dışındaki klasörün içeriği gösterilmez
			if strings.Contains(err.Error(), "gizli") {
				t.Errorf("%s: %v", p, err)
			}
			continue
		}
		if !errors.Is(err, ErrNotFound) || !strings.HasSuffix(err.Error(), p+want) && !(p == "dolu/yok.go" && strings.HasSuffix(err.Error(), want)) {
			t.Errorf("%s: %v, want suffix %s", p, err, want)
		}
	}
}
