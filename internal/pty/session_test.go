package pty

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func start(t *testing.T) *Session {
	t.Helper()
	s, err := Start(Options{Env: []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func run(t *testing.T, s *Session, cmd, dir string, timeout time.Duration) Result {
	t.Helper()
	res, err := s.Run(context.Background(), cmd, dir, timeout)
	if err != nil {
		t.Fatalf("Run(%q): %v", cmd, err)
	}
	return res
}

func TestRunOutputAndExitCode(t *testing.T) {
	s := start(t)
	dir := t.TempDir()

	res := run(t, s, "echo hello; echo err >&2", dir, 5*time.Second)
	if res.Output != "hello\nerr\n" || res.ExitCode != 0 || res.TimedOut {
		t.Fatalf("res = %+v", res)
	}
	if res := run(t, s, "false", dir, 5*time.Second); res.ExitCode != 1 {
		t.Fatalf("false exit = %d", res.ExitCode)
	}
	if res := run(t, s, "sh -c 'exit 42'", dir, 5*time.Second); res.ExitCode != 42 || res.Output != "" {
		t.Fatalf("res = %+v", res)
	}
	if res := run(t, s, "printf 'no newline'", dir, 5*time.Second); res.Output != "no newline" {
		t.Fatalf("output = %q", res.Output)
	}
}

func TestEnvPersistsButDirResets(t *testing.T) {
	s := start(t)
	dir := t.TempDir()
	os.Mkdir(filepath.Join(dir, "sub"), 0o755)

	run(t, s, "export AGENT_X=42; cd sub", dir, 5*time.Second)
	res := run(t, s, "echo $AGENT_X; pwd", dir, 5*time.Second)
	real, _ := filepath.EvalSymlinks(dir)
	lines := strings.Split(strings.TrimSpace(res.Output), "\n")
	if lines[0] != "42" || (lines[1] != dir && lines[1] != real) {
		t.Fatalf("output = %q (dir %s)", res.Output, dir)
	}

	if res := run(t, s, "echo unreachable", filepath.Join(dir, "missing"), 5*time.Second); res.ExitCode == 0 || strings.Contains(res.Output, "unreachable") {
		t.Fatalf("missing dir: %+v", res)
	}
}

func TestANSIStripped(t *testing.T) {
	s := start(t)
	res := run(t, s, `printf '\033[1;31mred\033[0m \033]0;title\007ok\n'`, t.TempDir(), 5*time.Second)
	if res.Output != "red ok\n" {
		t.Fatalf("output = %q", res.Output)
	}
}

func TestTimeoutInterruptsAndSessionRecovers(t *testing.T) {
	s := start(t)
	dir := t.TempDir()
	begin := time.Now()
	res := run(t, s, "echo started; sleep 30", dir, 500*time.Millisecond)
	if !res.TimedOut || res.ExitCode != -1 || !strings.Contains(res.Output, "started") {
		t.Fatalf("res = %+v", res)
	}
	if took := time.Since(begin); took > 5*time.Second {
		t.Fatalf("timeout took %s", took)
	}
	if res := run(t, s, "echo after", dir, 5*time.Second); res.Output != "after\n" {
		t.Fatalf("session not usable after timeout: %+v", res)
	}
}

func TestUnbalancedQuoteRecovers(t *testing.T) {
	s := start(t)
	dir := t.TempDir()
	res := run(t, s, `echo "unterminated`, dir, 500*time.Millisecond)
	if !res.TimedOut {
		t.Fatalf("res = %+v", res)
	}
	if res := run(t, s, "echo fine", dir, 5*time.Second); res.Output != "fine\n" {
		t.Fatalf("after unbalanced quote: %+v", res)
	}
}

func TestStdinIsNotTheTerminal(t *testing.T) {
	s := start(t)
	// Argümansız cat, işaret satırını yutmamalı; hemen EOF görmeli.
	res := run(t, s, "cat; echo done", t.TempDir(), 5*time.Second)
	if res.TimedOut || res.Output != "done\n" {
		t.Fatalf("res = %+v", res)
	}
}

func TestShellExitRestarts(t *testing.T) {
	s := start(t)
	dir := t.TempDir()
	res := run(t, s, "echo bye; exit 3", dir, 5*time.Second)
	if !res.Restarted || res.ExitCode != 3 || res.Output != "bye\n" {
		t.Fatalf("res = %+v", res)
	}
	if res := run(t, s, "echo back", dir, 5*time.Second); res.Output != "back\n" {
		t.Fatalf("after restart: %+v", res)
	}
}

func TestLargeOutputIsCapped(t *testing.T) {
	s, err := Start(Options{MaxOutput: 1000})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	res := run(t, s, "seq 1 5000; echo END", t.TempDir(), 10*time.Second)
	if !res.Truncated || !strings.HasPrefix(res.Output, "1\n2\n") || !strings.HasSuffix(res.Output, "5000\nEND\n") || !strings.Contains(res.Output, "bayt çıktı atıldı") {
		t.Fatalf("truncated=%v len=%d head=%q tail=%q", res.Truncated, len(res.Output), res.Output[:20], res.Output[len(res.Output)-20:])
	}
	if len(res.Output) > 1100 {
		t.Fatalf("output not capped: %d bytes", len(res.Output))
	}
}

func TestCallerCancel(t *testing.T) {
	s := start(t)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(300 * time.Millisecond); cancel() }()
	_, err := s.Run(ctx, "sleep 30", t.TempDir(), 0)
	if err == nil {
		t.Fatal("expected context error")
	}
	if res := run(t, s, "echo ok", t.TempDir(), 5*time.Second); res.Output != "ok\n" {
		t.Fatalf("after cancel: %+v", res)
	}
}

func TestClosed(t *testing.T) {
	s := start(t)
	s.Close()
	if _, err := s.Run(context.Background(), "echo", t.TempDir(), time.Second); err != ErrClosed {
		t.Fatalf("err = %v", err)
	}
}

func TestShellQuote(t *testing.T) {
	if got := shellQuote(`a'b c`); got != `'a'\''b c'` {
		t.Fatalf("got %s", got)
	}
}

// Regresyon: kabuğa LC_ALL=C.UTF-8 dayatılıyordu. Bu yerel ayar her sistemde
// yoktur; olmadığında programlar her çıktıya uyarı ekler. Kabuk, kullanıcının
// yerel ayarını olduğu gibi almalı.
func TestLocaleIsNotForced(t *testing.T) {
	s, err := Start(Options{Env: []string{"PATH=" + os.Getenv("PATH"), "LANG=tr_TR.UTF-8"}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	res := run(t, s, `echo "all=${LC_ALL-unset} lang=$LANG"`, t.TempDir(), 5*time.Second)
	if res.Output != "all=unset lang=tr_TR.UTF-8\n" {
		t.Fatalf("locale overridden: %q", res.Output)
	}
}

// macOS terminali yavaş okunan çıktıda satır sonunu "\r\r\n" yazabilir; çıktı
// nereden bölünürse bölünsün fazladan \r ne modele ne ekrana gider. Satır
// ortasındaki tek \r (ilerleme çubuğu) korunur.
func TestRepeatedCarriageReturns(t *testing.T) {
	marker := newMarker()
	in := "bir\r\r\n%10\r%20\r\r\r\niki\r\n" + strings.Repeat("uzun satır ", 10) + "\r\r\n\r\r\n" + marker + ":7\r\r\n"
	want := "bir\n%10\r%20\niki\n" + strings.Repeat("uzun satır ", 10) + "\n"
	for size := 1; size <= len(in); size++ {
		chunks := make(chan []byte, len(in))
		for b := []byte(in); len(b) > 0; {
			n := min(size, len(b))
			chunks <- b[:n]
			b = b[n:]
		}
		var live strings.Builder
		s := &Session{chunks: chunks, opts: Options{OnOutput: func(text string) { live.WriteString(text) }}}
		out, code, err := s.collect(context.Background(), marker, 1<<20)
		if err != nil || code != 7 || out.String() != want {
			t.Fatalf("size %d: code=%d err=%v\n got %q\nwant %q", size, code, err, out.String(), want)
		}
		if got := strings.TrimRight(live.String(), "\n"); got != strings.TrimRight(want, "\n") {
			t.Fatalf("size %d: live = %q", size, got)
		}
	}
}

// Aynı durum gerçek terminalle: okuma bilerek yavaşlatılır.
func TestSlowReaderGetsCleanLines(t *testing.T) {
	s := start(t)
	s.opts.OnOutput = func(string) { time.Sleep(time.Millisecond) }
	out := run(t, s, "seq 1 40000", t.TempDir(), 20*time.Second).Output
	if n := strings.Count(out, "\r"); n != 0 || !strings.HasSuffix(out, "\n39999\n40000\n") {
		t.Errorf("%d stray carriage returns, len=%d", n, len(out))
	}
}
