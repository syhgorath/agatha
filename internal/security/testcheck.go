package security

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// TestCheck, bir kabuk komutunun çalıştırdığı test komutudur. İzin kararında
// kullanılmaz: motor, son testleri düşen bir oturumun "bitti" demesini
// yakalamak için kullanır.
type TestCheck struct {
	Command string // kullanıcıya ve modele gösterilen özgün komut
	Dir     string // komutun çalıştığı dizin (workspace root'a göre)
	// Masked, komutun çıkış kodunun testin sonucunu göstermediğini söyler
	// (ör. "go test ./... | tail"): başarı, testlerin geçtiğine kanıt sayılmaz.
	Masked bool
	// NoTarget, "go test" hedeflerinin hiçbirinin var olmadığını söyler: komut
	// düşer ama hiçbir test çalışmamıştır.
	NoTarget bool

	scope CommandScope
}

var (
	redirection = regexp.MustCompile(`\s*(\d|&)?>+\s*(&\d|\S+)`)
	envAssign   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=\S*$`)
	quotes      = strings.NewReplacer(`"`, "", `'`, "")
)

// neutralTestFlags, hangi testlerin çalıştığını değiştirmeyen bayraklardır.
var neutralTestFlags = []string{"-v", "-race", "-count", "-cover", "-q", "--verbose", "--quiet", "-timeout"}

// NewTestCheck, komut bir test komutu içeriyorsa onu döner. "&&" zincirleri,
// baştaki "cd dizin", ortam değişkeni atamaları ve yönlendirmeler tanınır.
func NewTestCheck(command, workdir string) (TestCheck, bool) {
	c := TestCheck{Command: strings.TrimSpace(command), Dir: path.Clean(filepath.ToSlash(workdir))}
	for _, part := range strings.Split(redirection.ReplaceAllString(command, ""), "&&") {
		masked := false
		if i := strings.IndexAny(part, "|;&\n"); i >= 0 {
			part, masked = part[:i], true
		}
		argv := strings.Fields(quotes.Replace(part))
		for len(argv) > 0 && envAssign.MatchString(argv[0]) {
			argv = argv[1:]
		}
		if len(argv) == 0 {
			continue
		}
		if argv[0] == "cd" && len(argv) == 2 {
			if path.IsAbs(argv[1]) {
				c.Dir = path.Clean(argv[1])
			} else {
				c.Dir = path.Join(c.Dir, argv[1])
			}
			continue
		}
		argv[0] = filepath.Base(argv[0])
		if !isTestCommand(argv) {
			continue
		}
		c.Masked = masked
		c.scope.Argv = slices.DeleteFunc(argv, func(a string) bool {
			name, _, _ := strings.Cut(a, "=")
			return slices.Contains(neutralTestFlags, name)
		})
		return c, true
	}
	return TestCheck{}, false
}

// MarkMissingTarget, NoTarget'ı root altındaki dosyalara bakarak belirler.
func (c *TestCheck) MarkMissingTarget(root string) {
	if c.scope.Argv[0] != "go" {
		return
	}
	dir := c.Dir
	if !path.IsAbs(dir) {
		dir = path.Join(filepath.ToSlash(root), dir)
	}
	found, targets := false, 0
	for _, a := range c.scope.Argv[2:] {
		if !strings.HasPrefix(a, "./") && !strings.HasPrefix(a, "../") {
			continue // modül yolu ya da bayrak değeri: var olup olmadığı bilinmez
		}
		targets++
		if _, err := os.Stat(path.Join(dir, strings.TrimSuffix(a, "..."))); err == nil {
			found = true
		}
	}
	c.NoTarget = targets > 0 && !found
}

func isTestCommand(argv []string) bool {
	arg := func(i int) string {
		if i < len(argv) {
			return argv[i]
		}
		return ""
	}
	switch argv[0] {
	case "pytest", "jest", "vitest", "rspec", "phpunit", "ctest", "tox":
		return true
	case "go", "cargo", "dotnet", "swift", "mix", "deno":
		return arg(1) == "test"
	case "npm", "pnpm", "yarn", "bun":
		return arg(1) == "test" || arg(1) == "run" && strings.HasPrefix(arg(2), "test")
	case "npx":
		return arg(1) == "jest" || arg(1) == "vitest"
	case "python", "python3":
		return arg(1) == "-m" && (arg(2) == "pytest" || arg(2) == "unittest")
	case "make":
		return arg(1) == "test" || arg(1) == "check"
	case "mvn", "mvnw", "gradle", "gradlew":
		return slices.Contains(argv, "test") || slices.Contains(argv, "verify") || slices.Contains(argv, "check")
	}
	return false
}

// OnlyDocs, dosyaların hepsinin belge olduğunu söyler. ".txt" sayılmaz:
// requirements.txt ve CMakeLists.txt gibi dosyalar davranışı değiştirir.
func OnlyDocs(files ...string) bool {
	return len(files) > 0 && !slices.ContainsFunc(files, func(f string) bool {
		return !slices.Contains([]string{".md", ".markdown", ".rst", ".adoc"}, strings.ToLower(path.Ext(filepath.ToSlash(f))))
	})
}

// Covers, c geçtiğinde o'nun da geçmiş sayılıp sayılmayacağını söyler: aynı
// testler ya da onları içeren daha geniş bir koşu. Emin olunamıyorsa false.
func (c TestCheck) Covers(o TestCheck) bool {
	if o.NoTarget && !c.NoTarget && c.scope.Argv[0] == o.scope.Argv[0] {
		// Gerçek denemede qwen3:8b "go test ./tarih"i önce tarih klasöründe,
		// sonra doğru yerde çalıştırdı; geçen testler "düştü" diye bildirildi.
		return true
	}
	goAll := c.scope.Argv[0] == "go" && slices.Contains(c.scope.Argv, "./...")
	if c.Dir != o.Dir && !(c.Dir == "." && goAll && !path.IsAbs(o.Dir) && !strings.HasPrefix(o.Dir, "..")) {
		return false
	}
	// Fazladan bir bayrak (ör. -run X) koşuyu daraltır.
	for _, a := range c.scope.Argv[1:] {
		if strings.HasPrefix(a, "-") && !slices.Contains(o.scope.Argv, a) {
			return false
		}
	}
	if c.scope.Covers(o.scope) {
		return true
	}
	// "pytest", "pytest tests/x.py"yi kapsar; bağımsız "go test" ise yalnızca
	// bulunduğu paketi çalıştırır.
	n := len(c.scope.Argv)
	return c.scope.Argv[0] != "go" && n <= len(o.scope.Argv) && slices.Equal(c.scope.Argv, o.scope.Argv[:n])
}
