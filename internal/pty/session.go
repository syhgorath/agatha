// Package pty, komutları kalıcı bir kabuk oturumunda sözde terminal (PTY)
// üzerinden çalıştırır.
//
// Oturum boyunca tek bir bash süreci yaşar; ortam değişkenleri komutlar
// arasında korunur. Çalışma dizini ise güvenlik için her komutta yeniden
// ayarlanır (bir "cd .." sonraki salt okunur komutları workspace dışına
// taşıyamasın diye). Komutun bitişi ve çıkış kodu, komuttan sonra yazdırılan
// tek kullanımlık bir işaret (sentinel) satırıyla tespit edilir.
package pty

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/creack/pty"
)

const (
	// DefaultMaxOutput, bir komut için bellekte tutulan en fazla çıktıdır.
	// Aşılırsa baştan ve sondan yarısı tutulur, ortası atılır.
	DefaultMaxOutput = 1 << 20
	// interruptGrace, Ctrl-C'den sonra kabuğun toparlanması için beklenen süredir.
	interruptGrace = 3 * time.Second
	// interruptRetry, yanıt gelmezse Ctrl-C'nin yinelenmesi için geçen süredir;
	// SIGINT'te temizlik yapan bir komuta zaman bırakır.
	interruptRetry = time.Second
	// interruptRepeat, ilk yinelemeden sonrakilerin aralığıdır: yinelenen
	// Ctrl-C de aynı ana denk gelip kaçabilir.
	interruptRepeat = 400 * time.Millisecond
	// startTimeout, kabuğun ilk işareti yazması için beklenen süredir.
	startTimeout = 5 * time.Second
)

// ErrClosed, kapatılmış bir oturumda Run çağrıldığında döner.
var ErrClosed = errors.New("pty session closed")

// Result, tek bir komutun sonucudur.
type Result struct {
	Output    string // ANSI kodları temizlenmiş, \r'siz çıktı
	ExitCode  int    // -1: zaman aşımı; kabuk "exit N" ile sonlandıysa N
	TimedOut  bool
	Truncated bool // çıktı DefaultMaxOutput'u aştı, ortası atıldı
	Restarted bool // kabuk komut sırasında öldü ve yeniden başlatılacak
}

// Options, oturum ayarlarıdır.
type Options struct {
	Shell string // varsayılan: /bin/bash
	// Command doluysa Shell yerine çalışır ve etkileşimli bir bash açmalıdır
	// (ör. ssh). Env yalnızca bu yerel sürece geçer.
	Command []string
	// StartTimeout, kabuğun hazır olması için beklenen süredir; varsayılan 5 sn.
	StartTimeout time.Duration
	Env          []string // kabuğun ortamı; nil ise os.Environ()
	MaxOutput    int      // varsayılan: DefaultMaxOutput
	// OnOutput doluysa komut çalışırken çıktısı (ANSI'siz) parça parça verilir.
	// Komutun okunmasını bekletir; hızlı dönmelidir.
	OnOutput func(string)
}

// Session, tek bir kalıcı kabuk sürecidir. Run çağrıları sıraya alınır.
type Session struct {
	opts Options

	mu       sync.Mutex
	cmd      *exec.Cmd
	ptmx     *os.File
	chunks   chan []byte // okuyucu goroutine'den gelen ham çıktı; kapanırsa kabuk öldü
	closed   bool
	starting bool // hazırlık komutları çalışıyor
}

// Start, yeni bir kabuk oturumu başlatır.
func Start(opts Options) (*Session, error) {
	s := New(opts)
	if err := s.spawn(context.Background()); err != nil {
		return nil, err
	}
	return s, nil
}

// New, kabuğu ilk Run'da başlayan bir oturum döner.
func New(opts Options) *Session {
	if opts.Shell == "" {
		opts.Shell = "/bin/bash"
	}
	if opts.Env == nil {
		opts.Env = os.Environ()
	}
	if opts.MaxOutput <= 0 {
		opts.MaxOutput = DefaultMaxOutput
	}
	if opts.StartTimeout <= 0 {
		opts.StartTimeout = startTimeout
	}
	if len(opts.Command) == 0 {
		opts.Command = []string{opts.Shell, "--noprofile", "--norc", "--noediting"}
	}
	return &Session{opts: opts}
}

// StartError, kabuğun hiç başlamadığını söyler; komut çalışmamıştır.
type StartError struct {
	Output string // sürecin yazdığı (ör. ssh'ın hata iletisi)
	Err    error
}

func (e *StartError) Error() string {
	if e.Output == "" {
		return "shell did not start: " + e.Err.Error()
	}
	return "shell did not start: " + e.Err.Error() + ": " + e.Output
}

func (e *StartError) Unwrap() error { return e.Err }

func (s *Session) spawn(ctx context.Context) error {
	cmd := exec.Command(s.opts.Command[0], s.opts.Command[1:]...)
	cmd.Env = append(append([]string(nil), s.opts.Env...),
		"PS1=", "PS2=", "PROMPT_COMMAND=", "TERM=dumb", "PAGER=cat", "GIT_PAGER=cat")
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 50, Cols: 250})
	if err != nil {
		return fmt.Errorf("pty start: %w", err)
	}
	s.cmd, s.ptmx = cmd, ptmx
	s.chunks = make(chan []byte, 64)
	go readLoop(ptmx, s.chunks)

	// Yankıyı ve geçmişi kapat, ardından kabuğun hazır olduğunu işaretle doğrula.
	ctx, cancel := context.WithTimeout(ctx, s.opts.StartTimeout)
	defer cancel()
	s.starting = true
	defer func() { s.starting = false }()
	if out, _, err := s.exchange(ctx, startLine, 4096); err != nil {
		s.kill()
		return &StartError{Output: startOutput(out.String()), Err: err}
	}
	return nil
}

const startLine = "stty -echo 2>/dev/null; set +o history; set +m"

// startOutput, yankılanan hazırlık satırlarını atar.
func startOutput(out string) string {
	var keep []string
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.Contains(l, startLine) && !strings.Contains(l, markerPrefix) {
			keep = append(keep, l)
		}
	}
	return strings.Join(keep, "\n")
}

func readLoop(r io.Reader, out chan<- []byte) {
	defer close(out)
	buf := make([]byte, 32*1024)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			out <- append([]byte(nil), buf[:n]...)
		}
		if err != nil {
			return
		}
	}
}

// Run, command'ı dir dizininde çalıştırır. timeout <= 0 ise yalnızca ctx
// geçerlidir. Zaman aşımında komut Ctrl-C ile kesilir; kabuk toparlanamazsa
// yeniden başlatılır. Oturum her durumda bir sonraki Run için kullanılabilir.
func (s *Session) Run(ctx context.Context, command, dir string, timeout time.Duration) (Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return Result{ExitCode: -1}, ErrClosed
	}
	if s.cmd == nil {
		if err := s.spawn(ctx); err != nil {
			return Result{ExitCode: -1}, err
		}
	}

	runCtx := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	// Komut bir grup içinde ve stdin'i /dev/null'a bağlı çalışır: böylece
	// girdi okuyan bir komut (ör. argümansız cat) kabuğa yazılan işaret
	// satırını tüketemez; etkileşimli girdi desteklenmez.
	line := fmt.Sprintf("cd -- %s && {\n%s\n} </dev/null", shellQuote(dir), command)
	out, code, err := s.exchange(runCtx, line, s.opts.MaxOutput)
	res := Result{Output: out.String(), ExitCode: code, Truncated: out.truncated}

	switch {
	case err == nil:
		return res, nil
	case errors.Is(err, errShellExited):
		// Komut kabuğu sonlandırdı (ör. "exit 3"): çıkış kodu sürecin kendisinden
		// alınır; etkileşimli bash'in yazdığı "exit" satırı atılır.
		res.ExitCode, res.Restarted = s.reap(), true
		res.Output = strings.TrimSuffix(res.Output, "exit\n")
		return res, nil
	case runCtx.Err() != nil:
		res.ExitCode, res.TimedOut = -1, true
		if !s.interrupt() {
			s.kill()
			res.Restarted = true
		}
		if ctx.Err() != nil { // çağıranın kendi iptali: zaman aşımı değil
			return res, ctx.Err()
		}
		return res, nil
	default:
		s.kill()
		return res, err
	}
}

var errShellExited = errors.New("shell exited")

// exchange, line'ı kabuğa yazar ve tek kullanımlık işaret satırı gelene kadar
// çıktıyı toplar. Dönen çıkış kodu, line'daki son komutunkidir.
func (s *Session) exchange(ctx context.Context, line string, max int) (*capped, int, error) {
	marker := newMarker()
	script := fmt.Sprintf("%s\nprintf '\\n%s:%%d\\n' $?\n", line, marker)
	if _, err := io.WriteString(s.ptmx, script); err != nil {
		return newCapped(max), -1, errShellExited
	}
	return s.collect(ctx, marker, max)
}

func (s *Session) collect(ctx context.Context, marker string, max int) (*capped, int, error) {
	out := newCapped(max)
	// printf'in yazdığı "\n" PTY'de "\r\n" olur; işaretten önceki bu satır sonu da tüketilir.
	re := regexp.MustCompile(`(?:\r*\n)?` + regexp.QuoteMeta(marker) + `:(\d+)\r*\n`)
	live := tap{marker: []byte(marker)}
	if max > 0 && !s.starting { // kabuğun kendi hazırlık komutları gösterilmez
		live.out = s.opts.OnOutput
	}
	var pending []byte // işaret iki parçaya bölünmüş gelebilir diye sonun bir kısmı tutulur
	keep := len(marker) + 16
	for {
		select {
		case <-ctx.Done():
			out.Write(clean(pending))
			return out, -1, ctx.Err()
		case chunk, ok := <-s.chunks:
			if !ok {
				out.Write(clean(pending))
				return out, -1, errShellExited
			}
			live.write(chunk)
			pending = append(pending, chunk...)
			if loc := re.FindSubmatchIndex(pending); loc != nil {
				out.Write(clean(pending[:loc[0]]))
				code, _ := strconv.Atoi(string(pending[loc[2]:loc[3]]))
				return out, code, nil
			}
			if len(pending) > keep {
				cut := safeCut(pending, len(pending)-keep)
				out.Write(clean(pending[:cut]))
				pending = append([]byte(nil), pending[cut:]...)
			}
		}
	}
}

// tap, canlı çıktıyı işaret satırını göstermeden iletir. Yalnızca işaretin ya
// da bir kaçış dizisinin başı olabilecek son baytlar bekletilir; yavaş bir
// komutun kısa son satırı hemen görünür.
type tap struct {
	out    func(string)
	marker []byte
	buf    []byte
	done   bool
}

func (t *tap) write(chunk []byte) {
	if t.out == nil || t.done {
		return
	}
	t.buf = append(t.buf, chunk...)
	cut := len(t.buf)
	if i := bytes.Index(t.buf, t.marker); i >= 0 {
		cut, t.done = i, true
	} else {
		for n := min(len(t.marker)-1, len(t.buf)); n > 0; n-- {
			if bytes.HasSuffix(t.buf, t.marker[:n]) {
				cut -= n
				break
			}
		}
		if i := bytes.LastIndexByte(t.buf[:cut], 0x1b); i >= 0 && cut-i < 64 && ansiRe.FindIndex(t.buf[i:cut]) == nil {
			cut = i
		}
		for cut > 0 && t.buf[cut-1] == '\r' {
			cut--
		}
	}
	if text := clean(t.buf[:cut]); len(text) > 0 {
		t.out(string(text))
	}
	t.buf = append([]byte(nil), t.buf[cut:]...)
}

// interrupt, çalışan komutu Ctrl-C ile keser ve kabuğun yeniden komut
// çalıştırabildiğini doğrular. Başarısızsa false döner.
//
// Tek işaret yetmez: Ctrl-C kabuk bir süreci başlatırken gelirse süreç sinyali
// kaçırabilir. Kabuk o zaman ya onu beklemeyi sürdürür ya da bir işaret yazıp
// ardından beklemeye başlar; iki durumda da sonraki komut askıda kalırdı. Bu
// yüzden ikinci bir Ctrl-C kalan süreci keser, Ctrl-C'siz son işaret de kabuğun
// kimseyi beklemediğini kanıtlar. Yanıt gelmezse baştan denenir.
func (s *Session) interrupt() bool {
	ctx, cancel := context.WithTimeout(context.Background(), interruptGrace)
	defer cancel()
	wait := interruptRetry
	for confirmed := 0; confirmed < 3; {
		if confirmed < 2 {
			if _, err := s.ptmx.Write([]byte{3}); err != nil {
				return false
			}
		}
		// Kesilen satırın kalıntıları (ör. kapanmamış tırnak) için önce boş bir
		// satır, ardından eşleşmesi beklenen yeni bir işaret gönderilir.
		try, stop := context.WithTimeout(ctx, wait)
		_, _, err := s.exchange(try, "", 0)
		stop()
		switch {
		case err == nil:
			confirmed++
		case errors.Is(err, errShellExited) || ctx.Err() != nil:
			return false
		default:
			confirmed, wait = 0, interruptRepeat
		}
	}
	return true
}

// reap, kendiliğinden sonlanan kabuğun çıkış kodunu alır ve kaynakları bırakır.
func (s *Session) reap() int {
	code := -1
	if state, err := s.cmd.Process.Wait(); err == nil {
		code = state.ExitCode()
	}
	_ = s.ptmx.Close()
	for range s.chunks {
	}
	s.cmd, s.ptmx, s.chunks = nil, nil, nil
	return code
}

func (s *Session) kill() {
	if s.cmd == nil {
		return
	}
	_ = s.cmd.Process.Kill()
	_ = s.ptmx.Close()
	_, _ = s.cmd.Process.Wait()
	for range s.chunks { // okuyucu goroutine'in bitmesini bekle
	}
	s.cmd, s.ptmx, s.chunks = nil, nil, nil
}

// Close, kabuğu sonlandırır.
func (s *Session) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	s.kill()
	return nil
}

const markerPrefix = "__AGENTD_DONE_"

func newMarker() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return markerPrefix + hex.EncodeToString(b) + "__"
}

// shellQuote, s'yi tek tırnaklı bir kabuk dizgisine çevirir.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// safeCut, tamponun cut noktasından bölünmesi bir "\r\n" çiftini ya da bir
// ANSI kaçış dizisini ikiye ayıracaksa kesme noktasını geriye çeker.
func safeCut(b []byte, cut int) int {
	if i := bytes.LastIndexByte(b[:cut], 0x1b); i >= 0 && cut-i < 64 {
		cut = i
	}
	for cut > 0 && b[cut-1] == '\r' {
		cut--
	}
	return cut
}

var ansiRe = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[@-Z\\-_]`)

// crlf, terminalin satır sonudur. macOS'ta çıktı yavaş okunursa çekirdek aynı
// satırın \r'sini birden çok kez yazabilir ("\r\r\n").
var crlf = regexp.MustCompile(`\r+\n`)

// clean, ANSI kaçış dizilerini ve satır sonlarındaki \r'leri temizler.
func clean(b []byte) []byte {
	b = ansiRe.ReplaceAll(b, nil)
	return crlf.ReplaceAll(b, []byte("\n"))
}

// capped, en fazla max baytı tutan bir tampondur: ilk yarı baştan, ikinci
// yarı sondan tutulur. max <= 0 ise hiçbir şey tutulmaz.
type capped struct {
	max       int
	head      []byte
	tail      []byte
	dropped   int
	truncated bool
}

func newCapped(max int) *capped { return &capped{max: max} }

func (c *capped) Write(p []byte) {
	if c.max <= 0 || len(p) == 0 {
		return
	}
	half := c.max / 2
	if room := half - len(c.head); room > 0 {
		n := min(room, len(p))
		c.head = append(c.head, p[:n]...)
		p = p[n:]
	}
	if len(p) == 0 {
		return
	}
	c.tail = append(c.tail, p...)
	if over := len(c.tail) - (c.max - half); over > 0 {
		c.dropped += over
		c.truncated = true
		c.tail = append([]byte(nil), c.tail[over:]...)
	}
}

func (c *capped) String() string {
	if !c.truncated {
		return string(c.head) + string(c.tail)
	}
	return fmt.Sprintf("%s\n… (%d bayt çıktı atıldı) …\n%s", c.head, c.dropped, c.tail)
}
