package fs

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const (
	maxNearbyWalk  = 5000 // aynı adlı dosyayı ararken bakılacak en fazla girdi
	maxNearbyNames = 20   // hatada gösterilecek en fazla ad
)

var errStopWalk = errors.New("stop")

// nearbyFiles, okunmak istenen ama var olmayan dosyanın yerine ne
// okunabileceğini söyler: aynı adlı dosyalar, yoksa klasöründeki dosyalar.
// Ölçümde model "aralik.go" okumak istedi (dosya aralik/ içindeydi) ve doğru yolu
// bulmak için her seferinde bir model çağrısı daha harcadı. Gizli klasörlere,
// vendor'a ve node_modules'a bakılmaz; sembolik linkler izlenmez.
func nearbyFiles(root, p string) string {
	realRoot, path, err := locate(root, p)
	if err != nil {
		return ""
	}
	var same []string
	seen := 0
	err = filepath.WalkDir(realRoot, func(file string, e fs.DirEntry, err error) error {
		if err != nil {
			return nil // okunamayan klasör atlanır
		}
		if seen++; seen > maxNearbyWalk || len(same) > maxNearbyNames {
			return errStopWalk
		}
		name := e.Name()
		if e.IsDir() && file != realRoot && (strings.HasPrefix(name, ".") || name == "vendor" || name == "node_modules") {
			return filepath.SkipDir
		}
		if e.Type().IsRegular() && name == filepath.Base(path) {
			if rel, err := filepath.Rel(realRoot, file); err == nil {
				same = append(same, fmt.Sprintf("%q", filepath.ToSlash(rel)))
			}
		}
		return nil
	})
	switch {
	case len(same) > maxNearbyNames: // __init__.py gibi bir ad yol göstermez
	case len(same) == 1 && err == nil:
		return "; did you mean " + same[0] + "?"
	case len(same) > 0:
		return "; files with this name: " + strings.Join(same, ", ")
	}

	dir, err := ResolveInRoot(root, filepath.Dir(path))
	if err != nil {
		return ""
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	var names []string
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		if len(names) == maxNearbyNames {
			names = append(names, "…")
			break
		}
		names = append(names, fmt.Sprintf("%q", e.Name()))
	}
	if len(names) == 0 {
		return ""
	}
	return "; files in that directory: " + strings.Join(names, ", ")
}
