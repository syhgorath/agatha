// Package tui, bölünmüş ekranlı terminal kokpitidir: solda sohbet, sağda
// ajanın kabuğunun canlı çıktısı, altta onay kartı (Faz 4e). Kart metni ve
// yanıt kuralları satır tabanlı CLI ile ortaktır.
package tui

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/syhgorath/agatha/internal/security"
)

// CardLines, onay kartının satırlarıdır; hiçbir satır kısaltılmaz.
func CardLines(reqs []security.ApprovalRequest) []string {
	var out []string
	for i, r := range reqs {
		star := ""
		if r.OnceOnly && len(reqs) > 1 {
			star = " *"
		}
		out = append(out, fmt.Sprintf("[%d] %s   (risk: %s)%s", i+1, Visible(r.Summary), r.Risk, star))
		for _, l := range strings.Split(strings.TrimRight(r.Detail, "\n"), "\n") {
			if l != "" {
				out = append(out, "      "+Visible(l))
			}
		}
	}
	return out
}

// Visible, terminali etkileyen karakterleri (ESC, satır başı, yön değiştirme)
// görünür kaçışlara çevirir: bir dosyanın ya da komutun içeriği onay kartının
// başka bir şey göstermesini sağlayamaz.
func Visible(s string) string {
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

// Prompt, kartın altındaki soruyu yazar.
func Prompt(reqs []security.ApprovalRequest) string {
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

// ParseAnswer, kullanıcının yanıtını isteklerle aynı sırada kararlara çevirir.
// Numara listesinde yer almayan istekler reddedilir. Düzenleme istendiyse
// düzenlenecek isteğin indeksi döner (yoksa -1).
func ParseAnswer(s string, reqs []security.ApprovalRequest) ([]security.Response, int, bool) {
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
