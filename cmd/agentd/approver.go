package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/syhgorath/agatha/internal/security"
	"github.com/syhgorath/agatha/internal/tui"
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
		fmt.Fprint(a.out, tui.Prompt(reqs))
		line, err := next()
		switch {
		case errors.Is(err, errNoInput):
			fmt.Fprintln(a.out, "\nYanıt alınamadı; tümü reddedildi.")
			return security.DenyAll{}.Approve(ctx, reqs)
		case err != nil:
			return nil, err
		}
		if resp, edit, ok := tui.ParseAnswer(line, reqs); ok {
			if edit >= 0 {
				fmt.Fprintf(a.out, "Şu an: %s\nYeni hali (boş: reddet) > ", tui.Visible(reqs[edit].EditValue))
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
	for _, l := range tui.CardLines(reqs) {
		fmt.Fprintln(a.out, "│ "+l)
	}
	fmt.Fprintln(a.out, "└──────────────────────────────────────────────────────────────")
}

// isTerminal, f'nin etkileşimli bir terminal olup olmadığını söyler.
func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
