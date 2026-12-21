package security

import (
	"path/filepath"
	"strings"
)

// CommandScope, bir kabuk komutu için verilen oturum boyu iznin kapsamıdır
// (docs/specs/product-behavior-and-eval-plan.md Bölüm 4, A4'):
//
//   - aynı program ve (varsa) aynı alt komut,
//   - argümanlar onaylananlarla aynı ya da onların alt kümesi; "X/..." biçimli
//     Go paket deseni altındaki yollar da kapsanır (./... → ./internal/...),
//   - hiçbir tarafta kabuk metakarakteri yok.
type CommandScope struct {
	Argv []string
}

// NewCommandScope, komutun kapsamını çıkarır. Komut boşsa ya da kabuk
// metakarakteri içeriyorsa oturum izni verilemez ve false döner.
func NewCommandScope(command string) (CommandScope, bool) {
	command = strings.TrimSpace(command)
	if command == "" || strings.ContainsAny(command, shellMetaChars) {
		return CommandScope{}, false
	}
	argv := strings.Fields(command)
	argv[0] = filepath.Base(argv[0])
	return CommandScope{Argv: argv}, true
}

// prefixLen, program ve alt komuttan oluşan sabit öneki uzunluğudur.
func (s CommandScope) prefixLen() int {
	if len(s.Argv) > 1 && !strings.HasPrefix(s.Argv[1], "-") {
		return 2
	}
	return 1
}

// Covers, o komutunun bu izin kapsamında kalıp kalmadığını söyler.
func (s CommandScope) Covers(o CommandScope) bool {
	if len(s.Argv) == 0 || len(o.Argv) == 0 {
		return false
	}
	n := s.prefixLen()
	if o.prefixLen() != n || len(o.Argv) < n {
		return false
	}
	for i := 0; i < n; i++ {
		if s.Argv[i] != o.Argv[i] {
			return false
		}
	}
	allowed := s.Argv[n:]
	for _, arg := range o.Argv[n:] {
		if !argCovered(arg, allowed) {
			return false
		}
	}
	return true
}

func argCovered(arg string, allowed []string) bool {
	for _, a := range allowed {
		if arg == a {
			return true
		}
		// "X/..." deseni, X altındaki her yolu ve deseni kapsar; ".." ile
		// yukarı çıkan yollar kapsanmaz.
		base, ok := strings.CutSuffix(a, "/...")
		if !ok {
			continue
		}
		target := strings.TrimSuffix(arg, "/...")
		if !strings.Contains(target, "..") && strings.HasPrefix(target, base+"/") {
			return true
		}
	}
	return false
}
