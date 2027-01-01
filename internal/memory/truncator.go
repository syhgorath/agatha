// Package memory, modelin bağlamını yönetir: uzun araç çıktılarını kırpar
// (tam çıktı dosyaya yazılır) ve bağlam dolmaya yaklaşınca eski adımları
// özetleyerek sıkıştırır.
package memory

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Varsayılanlar (policy.default.yaml: memory.truncator).
const (
	DefaultMaxLines      = 200
	DefaultMaxBytes      = 8192
	DefaultHeadKeep      = 30
	DefaultTailKeep      = 30
	DefaultMaxToolTokens = 800 // modele giden kırpılmış çıktının yaklaşık token tavanı
)

// Truncator, eşiği aşan araç çıktısını baş ve son satırlarına indirir; tam
// çıktıyı oturumun log dizinine yazar.
//
// Log dizini yalnızca sahibine açıktır (0700/0600): çıktı, modele gitmeden
// önce redakte edilmiş olsa da yerel kullanıcıya ait bir kayıttır. Belgedeki
// iskeletteki /tmp/agent-logs (0755/0644) herkesçe okunabilir olduğu için
// kullanılmaz.
type Truncator struct {
	Dir                string // oturumun log dizini; boşsa dosya yazılmaz
	MaxLines, MaxBytes int
	HeadKeep, TailKeep int
	MaxToolTokens      int
}

// NewTruncator, baseDir/<sessionID> altına yazan, varsayılan eşikli bir kırpıcı döner.
func NewTruncator(baseDir, sessionID string) *Truncator {
	t := &Truncator{MaxLines: DefaultMaxLines, MaxBytes: DefaultMaxBytes, HeadKeep: DefaultHeadKeep,
		TailKeep: DefaultTailKeep, MaxToolTokens: DefaultMaxToolTokens}
	if baseDir != "" && sessionID != "" {
		t.Dir = filepath.Join(baseDir, safeName(sessionID))
	}
	return t
}

// Result, kırpma sonucudur.
type Result struct {
	Output    string
	Truncated bool
	LogPath   string // tam çıktının yazıldığı dosya ("" yazılmadıysa)
}

// RemoveLogs, silinen oturumun baseDir altındaki loglarını kaldırır.
func RemoveLogs(baseDir, sessionID string) error {
	name := safeName(sessionID)
	if baseDir == "" || strings.Trim(name, ".") == "" { // "" ve ".." baseDir'in kendisini ya da üstünü gösterir
		return nil
	}
	return os.RemoveAll(filepath.Join(baseDir, name))
}

var unsafeChars = regexp.MustCompile(`[^A-Za-z0-9._-]`)

func safeName(s string) string { return unsafeChars.ReplaceAllString(s, "_") }

// Process, çıktı eşiği aşıyorsa kırpar. callID log dosyasının adıdır.
func (t *Truncator) Process(callID, output string) (Result, error) {
	lines := strings.Split(strings.TrimSuffix(output, "\n"), "\n")
	if len(lines) <= t.MaxLines && len(output) <= t.MaxBytes {
		return Result{Output: output}, nil
	}

	res := Result{Truncated: true}
	if t.Dir != "" {
		if err := os.MkdirAll(t.Dir, 0o700); err != nil {
			return Result{}, fmt.Errorf("log dizini oluşturulamadı: %w", err)
		}
		res.LogPath = filepath.Join(t.Dir, safeName(callID)+".log")
		if err := os.WriteFile(res.LogPath, []byte(output), 0o600); err != nil {
			return Result{}, fmt.Errorf("tam çıktı yazılamadı: %w", err)
		}
	}

	head, tail := t.HeadKeep, t.TailKeep
	if head+tail >= len(lines) { // satır az ama bayt fazla: ikiye böl
		head, tail = len(lines)/2, len(lines)-len(lines)/2
	}
	// Baş ve son bölümlerin her biri token tavanının yarısını aşmasın.
	budget := t.MaxToolTokens * 4 / 2
	headText := capBytes(strings.Join(lines[:head], "\n"), budget, false)
	tailText := capBytes(strings.Join(lines[len(lines)-tail:], "\n"), budget, true)
	omitted := len(lines) - head - tail

	where := "the full output was not saved"
	if res.LogPath != "" {
		where = "the full output was saved for the user at " + res.LogPath
	}
	res.Output = fmt.Sprintf("%s\n\n… [%d of %d lines, %d bytes omitted; %s. "+
		"To see more, run a narrower command (e.g. grep, head, tail) or read_file with start_line/end_line.] …\n\n%s\n",
		headText, omitted, len(lines), len(output)-len(headText)-len(tailText), where, tailText)
	return res, nil
}

// capBytes, s'yi en fazla n bayta indirir; fromEnd true ise sondan tutar.
// UTF-8 karakterleri ortadan bölünmez.
func capBytes(s string, n int, fromEnd bool) string {
	if n <= 0 || len(s) <= n {
		return s
	}
	if fromEnd {
		i := len(s) - n
		for i < len(s) && !utf8Start(s[i]) {
			i++
		}
		return "…" + s[i:]
	}
	i := n
	for i > 0 && !utf8Start(s[i]) {
		i--
	}
	return s[:i] + "…"
}

func utf8Start(b byte) bool { return b&0xC0 != 0x80 }
