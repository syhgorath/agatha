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

func (a *cliApprover) Approve(ctx context.Context, reqs []security.ApprovalRequest) ([]security.Response, error) {
	a.printCard(reqs)
	for attempt := 0; attempt < maxPromptAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		fmt.Fprint(a.out, prompt(reqs))
		line, err := a.in.ReadString('\n')
		if resp, edit, ok := parseAnswer(strings.TrimSpace(line), reqs); ok {
			if edit >= 0 {
				resp[edit] = a.readEdit(reqs[edit])
			}
			return resp, nil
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

// readEdit, düzenlenecek değerin yeni halini okur. Boş yanıt reddetmek demektir.
func (a *cliApprover) readEdit(r security.ApprovalRequest) security.Response {
	fmt.Fprintf(a.out, "Şu an: %s\nYeni hali (boş: reddet) > ", r.EditValue)
	line, _ := a.in.ReadString('\n')
	if line = strings.TrimSpace(line); line == "" {
		return security.Response{Verdict: security.VerdictDeny}
	}
	return security.Response{Verdict: security.VerdictEdit, Edited: line}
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

func prompt(reqs []security.ApprovalRequest) string {
	edit := ""
	if len(reqs) == 1 {
		if reqs[0].EditValue != "" {
			edit = "  [e] düzenleyip onayla"
		}
		return "[a] onayla  [d] reddet  [s] oturum boyu izin" + edit + " > "
	}
	for _, r := range reqs {
		if r.EditValue != "" {
			edit = "  eN: N'yi düzenle, kalanları onayla"
		}
	}
	return "[a] hepsini onayla  [d] hepsini reddet  [s] hepsine oturum boyu izin  ya da onaylananların numaraları (ör. 1,3)" + edit + " > "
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
