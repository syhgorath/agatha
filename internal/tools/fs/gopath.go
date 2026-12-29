package fs

import (
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// PackagePath, Go paket yolu olarak yazılmış bir dosya yolunu workspace
// yoluna çevirir: "go test" paketleri modül adıyla yazar ("uzun/aralik") ve
// ölçümde 8B ve 14B model altı koşunun üçünde bunu klasör sandı.
//
// Yalnızca kökteki go.mod'un modül adı atılır; o adda bir klasör yoksa ve
// kalan yol (ya da yeni bir dosyanın klasörü) workspace'te varsa.
func PackagePath(root, p string) (string, bool) {
	module := goModule(root)
	if module == "" || filepath.IsAbs(p) {
		return "", false
	}
	rest, ok := strings.CutPrefix(path.Clean(filepath.ToSlash(p)), module)
	if !ok || rest != "" && rest[0] != '/' {
		return "", false
	}
	rest = strings.TrimPrefix(rest, "/")
	if rest == "" {
		rest = "."
	}
	if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(module))); !errors.Is(err, os.ErrNotExist) {
		return "", false
	}
	if _, err := ResolveInRoot(root, rest); err == nil {
		return rest, true
	}
	dir := path.Dir(rest)
	real, err := ResolveInRoot(root, dir)
	if dir == "." || err != nil {
		return "", false
	}
	info, err := os.Stat(real)
	return rest, err == nil && info.IsDir()
}

// goModule, kökteki go.mod'un modül adıdır; yoksa "".
func goModule(root string) string {
	data, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return ""
	}
	for line := range strings.Lines(string(data)) {
		if f := strings.Fields(line); len(f) >= 2 && f[0] == "module" {
			return strings.Trim(f[1], "\"`")
		}
	}
	return ""
}
