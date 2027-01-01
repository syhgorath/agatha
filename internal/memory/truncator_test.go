package memory

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func lines(n int) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	return b.String()
}

func TestShortOutputUntouched(t *testing.T) {
	tr := NewTruncator(t.TempDir(), "s")
	in := lines(200)
	res, err := tr.Process("c1", in)
	if err != nil || res.Truncated || res.Output != in || res.LogPath != "" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

// E07 çekirdeği: 500 satırlık test çıktısı dosyaya yazılır, modele baş ve son 30 satır gider.
func TestLongOutputKeepsHeadAndTailAndSavesLog(t *testing.T) {
	base := t.TempDir()
	tr := NewTruncator(base, "sess/../x")
	in := lines(500)
	res, err := tr.Process("call 1", in)
	if err != nil || !res.Truncated {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if !strings.HasPrefix(res.Output, "line 1\n") || !strings.Contains(res.Output, "line 30\n") || strings.Contains(res.Output, "line 31\n") {
		t.Fatalf("head wrong:\n%s", res.Output)
	}
	if !strings.HasSuffix(res.Output, "line 500\n") || !strings.Contains(res.Output, "line 471\n") || strings.Contains(res.Output, "line 470\n") {
		t.Fatalf("tail wrong:\n%s", res.Output)
	}
	if !strings.Contains(res.Output, "440 of 500 lines") || !strings.Contains(res.Output, res.LogPath) || !strings.Contains(res.Output, "start_line") {
		t.Fatalf("notice missing:\n%s", res.Output)
	}

	// Log tam çıktıyı içerir, oturum dizini dışına çıkmaz ve yalnızca sahibine açıktır.
	if got, _ := os.ReadFile(res.LogPath); string(got) != in {
		t.Fatal("log does not contain the full output")
	}
	if rel, _ := filepath.Rel(base, res.LogPath); strings.HasPrefix(rel, "..") || strings.Count(rel, string(filepath.Separator)) != 1 {
		t.Fatalf("log path escapes base dir: %s", res.LogPath)
	}
	if info, _ := os.Stat(res.LogPath); info.Mode().Perm() != 0o600 {
		t.Fatalf("log perm = %o", info.Mode().Perm())
	}
	if info, _ := os.Stat(filepath.Dir(res.LogPath)); info.Mode().Perm() != 0o700 {
		t.Fatalf("log dir perm = %o", info.Mode().Perm())
	}
}

func TestFewButHugeLines(t *testing.T) {
	tr := NewTruncator("", "")
	in := strings.Repeat("ş", 5000) + "\n" + strings.Repeat("x", 20000) + "\n"
	res, err := tr.Process("c", in)
	if err != nil || !res.Truncated || res.LogPath != "" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	// Token tavanı: baş + son en fazla ~MaxToolTokens*4 bayt.
	if len(res.Output) > DefaultMaxToolTokens*4+400 {
		t.Fatalf("output %d bytes, over budget", len(res.Output))
	}
	if !strings.Contains(res.Output, "not saved") {
		t.Fatalf("output:\n%.200s", res.Output)
	}
	for _, r := range res.Output {
		if r == '\uFFFD' {
			t.Fatal("UTF-8 character split")
		}
	}
}

func TestRemoveLogsStaysInTheSessionDirectory(t *testing.T) {
	base := t.TempDir()
	for _, id := range []string{"a", "b"} {
		if err := os.MkdirAll(filepath.Join(base, id), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"", ".", "..", "../b", "a"} {
		if err := RemoveLogs(base, id); err != nil {
			t.Error(err)
		}
	}
	if err := RemoveLogs("", "b"); err != nil {
		t.Error(err)
	}
	left, err := os.ReadDir(base)
	if err != nil || len(left) != 1 || left[0].Name() != "b" {
		t.Errorf("left = %v, %v", left, err)
	}
}
