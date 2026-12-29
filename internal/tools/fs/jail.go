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
	realRoot, path, err := locate(workspaceRoot, p)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		if hint := suggestPath(realRoot, path); hint != "" && errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("%w: %s; did you mean %q? Paths are relative to the workspace root", ErrNotFound, p, hint)
		}
		return "", pathError(p, err)
	}
	if !within(realRoot, real) {
		return "", fmt.Errorf("%w: %s", ErrOutsideRoot, p)
	}
	return real, nil
}

// resolveNewInRoot, oluşturulacak bir dosyanın gerçek yolunu döner: var olan
// en yakın üst klasör sembolik linkleri açılarak denetlenir. Hedefi olmayan
// bir sembolik link "yok" sayılmaz; içinden yazmak root dışına çıkabilirdi.
func resolveNewInRoot(workspaceRoot, p string) (string, error) {
	realRoot, path, err := locate(workspaceRoot, p)
	if err != nil {
		return "", err
	}
	dir, rest := path, ""
	for {
		if _, err := os.Lstat(dir); err == nil {
			break
		} else if !errors.Is(err, os.ErrNotExist) || dir == filepath.Dir(dir) {
			return "", pathError(p, err)
		}
		dir, rest = filepath.Dir(dir), filepath.Join(filepath.Base(dir), rest)
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", pathError(p, err)
	}
	if !within(realRoot, real) {
		return "", fmt.Errorf("%w: %s", ErrOutsideRoot, p)
	}
	return filepath.Join(real, rest), nil
}

// locate, istenen yolu root'a göre mutlaklaştırır ve metinsel olarak root
// dışındaysa dosya sistemine bakmadan reddeder.
func locate(workspaceRoot, p string) (realRoot, path string, err error) {
	absRoot, err := filepath.Abs(workspaceRoot)
	if err != nil {
		return "", "", fmt.Errorf("resolve workspace root: %w", err)
	}
	realRoot, err = filepath.EvalSymlinks(absRoot)
	if err != nil {
		return "", "", fmt.Errorf("resolve workspace root: %w", err)
	}

	requested := p
	if !filepath.IsAbs(p) {
		p = filepath.Join(realRoot, p)
	}
	p = filepath.Clean(p)
	if !within(realRoot, p) && !within(absRoot, p) {
		return "", "", fmt.Errorf("%w: %s", ErrOutsideRoot, requested)
	}

	return realRoot, p, nil
}

// suggestPath, var olmayan bir yolun baştaki klasörleri atılınca workspace
// içinde var olan en uzun kısmını döner ("" = öneri yok). Gerçek denemede
// qwen3:8b Go paket adını ("uzun/aralik") klasör yolu sanıp aynı hatayı
// tekrarladı. Root dışına çıkan sembolik linkler önerilmez.
func suggestPath(realRoot, p string) string {
	rel, err := filepath.Rel(realRoot, p)
	if err != nil {
		return ""
	}
	parts := strings.Split(rel, string(filepath.Separator))
	for i := 1; i < len(parts); i++ {
		candidate := filepath.Join(parts[i:]...)
		if real, err := filepath.EvalSymlinks(filepath.Join(realRoot, candidate)); err == nil && within(realRoot, real) {
			return filepath.ToSlash(candidate)
		}
	}
	return ""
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
