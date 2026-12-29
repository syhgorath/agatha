package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/syhgorath/agatha/internal/security"
)

// maxPromptAttempts, geçersiz yanıttan sonra kaç kez yeniden sorulacağıdır.
const maxPromptAttempts = 3

// Onay zaman aşımları (policy.default.yaml: daemon.approval_timeout_min).
// Testler kısaltabilsin diye değişkendir.
var (
	defaultApprovalTimeout = 30 * time.Minute
	defaultApprovalWarn    = 25 * time.Minute
)

// cliApprover, onay isteklerini terminalde tek bir toplu kartla sorar.
// Yanıt okunamazsa (EOF) ya da geçersiz yanıt sürerse her şey reddedilir.
// Süre içinde yanıt gelmezse security.ErrApprovalTimeout döner ve oturum
// duraklatılır.
type cliApprover struct {
	lines     <-chan string // terminalden okunan satırlar; EOF'ta kapanır
	out       io.Writer
	warnAfter time.Duration
	timeout   time.Duration
	hold      func() (release func()) // nil değilse kart ekrandayken loglar bekletilir
}

func newCLIApprover(in io.Reader, out io.Writer) *cliApprover {
	lines := make(chan string)
	go func() {
		defer close(lines)
		r := bufio.NewReader(in)
		for {
			line, err := r.ReadString('\n')
			if line != "" || err == nil {
				lines <- line
			}
			if err != nil {
				return
			}
		}
	}()
	return &cliApprover{lines: lines, out: out, warnAfter: defaultApprovalWarn, timeout: defaultApprovalTimeout}
}

// errNoInput, terminal kapandığında (EOF) döner.
var errNoInput = errors.New("no input")

func (a *cliApprover) Approve(ctx context.Context, reqs []security.ApprovalRequest) ([]security.Response, error) {
	if a.hold != nil {
		defer a.hold()()
	}
	warn := time.NewTimer(a.warnAfter)
	defer warn.Stop()
	expire := time.NewTimer(a.timeout)
	defer expire.Stop()
	next := func() (string, error) {
		for {
			select {
			case line, ok := <-a.lines:
				if !ok {
					return "", errNoInput
				}
				return strings.TrimSpace(line), nil
			case <-warn.C:
				fmt.Fprintf(a.out, "\n⚠ Onay %s içinde verilmezse oturum duraklatılacak (approval_expiring_soon).\n", (a.timeout - a.warnAfter).Round(time.Second))
			case <-expire.C:
				fmt.Fprintln(a.out, "\nOnay süresi doldu; oturum duraklatıldı.")
				return "", security.ErrApprovalTimeout
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
	}

	a.printCard(reqs)
	for attempt := 0; attempt < maxPromptAttempts; attempt++ {
		fmt.Fprint(a.out, prompt(reqs))
		line, err := next()
		switch {
		case errors.Is(err, errNoInput):
			fmt.Fprintln(a.out, "\nYanıt alınamadı; tümü reddedildi.")
			return security.DenyAll{}.Approve(ctx, reqs)
		case err != nil:
			return nil, err
		}
		if resp, edit, ok := parseAnswer(line, reqs); ok {
			if edit >= 0 {
				fmt.Fprintf(a.out, "Şu an: %s\nYeni hali (boş: reddet) > ", visible(reqs[edit].EditValue))
				edited, err := next()
				switch {
				case errors.Is(err, errNoInput) || edited == "":
					resp[edit] = security.Response{Verdict: security.VerdictDeny}
				case err != nil:
					return nil, err
				default:
					resp[edit] = security.Response{Verdict: security.VerdictEdit, Edited: edited}
				}
			}
			return resp, nil
		}
		fmt.Fprintln(a.out, "Geçersiz yanıt.")
	}
	fmt.Fprintln(a.out, "Geçerli yanıt alınamadı; tümü reddedildi.")
	return security.DenyAll{}.Approve(ctx, reqs)
}

func (a *cliApprover) printCard(reqs []security.ApprovalRequest) {
	fmt.Fprintln(a.out, "\n┌─ ONAY GEREKİYOR ─────────────────────────────────────────────")
	for i, r := range reqs {
		star := ""
		if r.OnceOnly && len(reqs) > 1 {
			star = " *"
		}
		fmt.Fprintf(a.out, "│ [%d] %s   (risk: %s)%s\n", i+1, visible(r.Summary), r.Risk, star)
		for _, l := range strings.Split(strings.TrimRight(r.Detail, "\n"), "\n") {
			if l != "" {
				fmt.Fprintf(a.out, "│       %s\n", visible(l))
			}
		}
	}
	fmt.Fprintln(a.out, "└──────────────────────────────────────────────────────────────")
}

// visible, terminali etkileyen karakterleri (ESC, satır başı, yön değiştirme)
// görünür kaçışlara çevirir: bir dosyanın ya da komutun içeriği onay kartının
// başka bir şey göstermesini sağlayamaz.
func visible(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r)) {
			b.WriteString(strings.Trim(strconv.QuoteRuneToASCII(r), "'"))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func prompt(reqs []security.ApprovalRequest) string {
	edit := ""
	if len(reqs) == 1 {
		if reqs[0].EditValue != "" {
			edit = "  [e] düzenleyip onayla"
		}
		session := "  [s] oturum boyu izin"
		if reqs[0].OnceOnly {
			// Oturum izni verilemez; "s" yalnızca onaylardı, kullanıcıyı yanıltmasın.
			session = "  (oturum boyu izin verilemez)"
		}
		return "[a] onayla  [d] reddet" + session + edit + " > "
	}
	for _, r := range reqs {
		if r.EditValue != "" {
			edit = "  eN: N'yi düzenle, kalanları onayla"
		}
	}
	once := ""
	for _, r := range reqs {
		if r.OnceOnly {
			once = "  (* oturum boyu izin verilemez; s yalnızca onaylar)"
		}
	}
	return "[a] hepsini onayla  [d] hepsini reddet  [s] hepsine oturum boyu izin  ya da onaylananların numaraları (ör. 1,3)" + edit + once + " > "
}

// parseAnswer, kullanıcının yanıtını isteklerle aynı sırada kararlara çevirir.
// Numara listesinde yer almayan istekler reddedilir. Düzenleme istendiyse
// düzenlenecek isteğin indeksi döner (yoksa -1).
func parseAnswer(s string, reqs []security.ApprovalRequest) ([]security.Response, int, bool) {
	n := len(reqs)
	switch strings.ToLower(s) {
	case "a", "evet", "y", "yes":
		return security.All(n, security.VerdictApprove), -1, true
	case "e": // tek istekte düzenle; toplu kartta "eN" kullanılır
		if n == 1 && reqs[0].EditValue != "" {
			return security.All(n, security.VerdictApprove), 0, true
		}
		return nil, -1, false
	case "d", "h", "hayır", "n", "no":
		return security.All(n, security.VerdictDeny), -1, true
	case "s":
		return security.All(n, security.VerdictSessionAllow), -1, true
	case "":
		return nil, -1, false
	}
	if n == 1 {
		return nil, -1, false
	}
	if rest, ok := strings.CutPrefix(strings.ToLower(s), "e"); ok {
		i, err := strconv.Atoi(rest)
		if err != nil || i < 1 || i > n || reqs[i-1].EditValue == "" {
			return nil, -1, false
		}
		return security.All(n, security.VerdictApprove), i - 1, true
	}
	out := security.All(n, security.VerdictDeny)
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' }) {
		i, err := strconv.Atoi(f)
		if err != nil || i < 1 || i > n {
			return nil, -1, false
		}
		out[i-1].Verdict = security.VerdictApprove
	}
	return out, -1, true
}

// isTerminal, f'nin etkileşimli bir terminal olup olmadığını söyler.
func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
