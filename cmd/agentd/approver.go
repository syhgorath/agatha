package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/syhgorath/agatha/internal/security"
)

// maxPromptAttempts, geçersiz yanıttan sonra kaç kez yeniden sorulacağıdır.
const maxPromptAttempts = 3

// cliApprover, onay isteklerini terminalde tek bir toplu kartla sorar.
// Yanıt okunamazsa (EOF) ya da geçersiz yanıt sürerse her şey reddedilir.
type cliApprover struct {
	in  *bufio.Reader
	out io.Writer
}

func newCLIApprover(in io.Reader, out io.Writer) *cliApprover {
	return &cliApprover{in: bufio.NewReader(in), out: out}
}

func (a *cliApprover) Approve(ctx context.Context, reqs []security.ApprovalRequest) ([]security.Verdict, error) {
	a.printCard(reqs)
	for attempt := 0; attempt < maxPromptAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		fmt.Fprint(a.out, a.prompt(len(reqs)))
		line, err := a.in.ReadString('\n')
		if v, ok := parseVerdicts(strings.TrimSpace(line), len(reqs)); ok {
			return v, nil
		}
		if err != nil { // EOF: kimse yanıt vermeyecek
			fmt.Fprintln(a.out, "\nYanıt alınamadı; tümü reddedildi.")
			return security.DenyAll{}.Approve(ctx, reqs)
		}
		fmt.Fprintln(a.out, "Geçersiz yanıt.")
	}
	fmt.Fprintln(a.out, "Geçerli yanıt alınamadı; tümü reddedildi.")
	return security.DenyAll{}.Approve(ctx, reqs)
}

func (a *cliApprover) printCard(reqs []security.ApprovalRequest) {
	fmt.Fprintln(a.out, "\n┌─ ONAY GEREKİYOR ─────────────────────────────────────────────")
	for i, r := range reqs {
		fmt.Fprintf(a.out, "│ [%d] %s   (risk: %s)\n", i+1, r.Summary, r.Risk)
		for _, l := range strings.Split(strings.TrimRight(r.Detail, "\n"), "\n") {
			if l != "" {
				fmt.Fprintf(a.out, "│       %s\n", l)
			}
		}
	}
	fmt.Fprintln(a.out, "└──────────────────────────────────────────────────────────────")
}

func (a *cliApprover) prompt(n int) string {
	if n == 1 {
		return "[a] onayla  [d] reddet  [s] bu oturumda bu araca hep izin ver > "
	}
	return "[a] hepsini onayla  [d] hepsini reddet  [s] hepsine oturum boyu izin  ya da onaylananların numaraları (ör. 1,3) > "
}

// parseVerdicts, kullanıcının yanıtını isteklerle aynı sırada kararlara çevirir.
// Numara listesinde yer almayan istekler reddedilir.
func parseVerdicts(s string, n int) ([]security.Verdict, bool) {
	all := func(v security.Verdict) []security.Verdict {
		out := make([]security.Verdict, n)
		for i := range out {
			out[i] = v
		}
		return out
	}
	switch strings.ToLower(s) {
	case "a", "e", "evet", "y", "yes":
		return all(security.VerdictApprove), true
	case "d", "h", "hayır", "n", "no":
		return all(security.VerdictDeny), true
	case "s":
		return all(security.VerdictSessionAllow), true
	case "":
		return nil, false
	}
	if n == 1 {
		return nil, false
	}
	out := all(security.VerdictDeny)
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' }) {
		i, err := strconv.Atoi(f)
		if err != nil || i < 1 || i > n {
			return nil, false
		}
		out[i-1] = security.VerdictApprove
	}
	return out, true
}

// isTerminal, f'nin etkileşimli bir terminal olup olmadığını söyler.
func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
