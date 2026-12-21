// Package fs, workspace root'a hapsedilmiş dosya sistemi araçlarını içerir
// (read_file, list_dir). PTY'ye bağımlı değildir.
package fs

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var (
	// ErrOutsideRoot, yol workspace root dışına çıktığında döner.
	ErrOutsideRoot = errors.New("PERMISSION_DENIED: path escapes workspace root")
	// ErrNotFound, yol workspace içinde ama mevcut değilse döner.
	ErrNotFound = errors.New("NOT_FOUND: no such file or directory")
)

// ResolveInRoot, p yolunu workspaceRoot içine hapseder ve sembolik linkleri
// açılmış gerçek yolu döner (Workspace Root Jail).
//
// Göreli yollar root'a göre çözülür. Mutlak yollar ve sembolik linkler ancak
// çözümlendikten sonra root içinde kalıyorsa kabul edilir. Kontrol iki
// aşamalıdır: önce yol metinsel olarak root dışındaysa dosya sistemine hiç
// bakılmadan reddedilir (root dışındaki dosyaların varlığı sızmasın diye),
// ardından sembolik linkler açılıp gerçek yol yeniden denetlenir. Hata
// mesajları makinenin mutlak yollarını içermez, yalnızca istenen yolu içerir.
func ResolveInRoot(workspaceRoot, p string) (string, error) {
	absRoot, err := filepath.Abs(workspaceRoot)
	if err != nil {
		return "", fmt.Errorf("resolve workspace root: %w", err)
	}
	realRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return "", fmt.Errorf("resolve workspace root: %w", err)
	}

	requested := p
	if !filepath.IsAbs(p) {
		p = filepath.Join(realRoot, p)
	}
	p = filepath.Clean(p)
	if !within(realRoot, p) && !within(absRoot, p) {
		return "", fmt.Errorf("%w: %s", ErrOutsideRoot, requested)
	}

	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", pathError(requested, err)
	}
	if !within(realRoot, real) {
		return "", fmt.Errorf("%w: %s", ErrOutsideRoot, requested)
	}
	return real, nil
}

// within, path'in root'un kendisi ya da altında olup olmadığını söyler.
func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// pathError, dosya sistemi hatasını makinenin mutlak yolunu içermeyecek
// şekilde yeniden yazar; modele yalnızca istenen yol gösterilir.
func pathError(requested string, err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: %s", ErrNotFound, requested)
	}
	var pe *os.PathError
	if errors.As(err, &pe) {
		return fmt.Errorf("%s %s: %w", pe.Op, requested, pe.Err)
	}
	return err
}
