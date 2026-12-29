package engine

import (
	"regexp"
	"slices"
	"strings"

	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/security"
)

// maxFabricated, oturum hata ile bitmeden önce reddedilen uydurma cevap sayısıdır.
const maxFabricated = 2

// fabricatedEnvelope, satır başında bir araç çıktısı zarfının açılışıdır.
var fabricatedEnvelope = regexp.MustCompile(`(?m)^[ \t]*<untrusted_tool_output tool=`)

// hasFabricatedOutput, cevabın uydurulmuş bir araç çıktısı içerdiğini söyler.
// Zarfı yalnızca WrapUntrusted üretir. Kod bloğu ve satır içi anlatım (ör.
// Agatha'nın kendi kodunu açıklayan bir cevap) uydurma sayılmaz.
func hasFabricatedOutput(answer string) bool {
	var plain strings.Builder
	fenced := false
	for _, l := range strings.Split(answer, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			fenced = !fenced
			continue
		}
		if !fenced {
			plain.WriteString(l + "\n")
		}
	}
	return fabricatedEnvelope.MatchString(plain.String())
}

// verification, oturumdaki test koşularının son durumudur.
type verification struct {
	failed []security.TestCheck // düşen ve henüz geçtiği görülmeyen testler
	last   string               // son çalışan test komutu ("" = hiç çalışmadı)
	dirty  bool                 // son testten sonra dosya değişti
	denied bool                 // kullanıcı bir test komutunu reddetti; model zorlanmaz
	asked  bool                 // bu durum modele bir kez soruldu
}

// observe, sonuçlanan bir araç çağrısını işler.
func (v *verification) observe(a security.Assessment, outcome string) {
	switch {
	case a.Check == nil:
		if a.Transactional && outcome == "ok" && v.last != "" {
			v.dirty, v.asked = true, false
		}
	case outcome == "denied":
		v.denied = true
	case outcome == "ok" && a.Check.Masked:
		// Çıkış kodu testin sonucu değil: ne geçti ne düştü.
	case outcome == "ok":
		v.failed = slices.DeleteFunc(v.failed, func(f security.TestCheck) bool { return a.Check.Covers(f) })
		v.last, v.dirty, v.denied, v.asked = a.Check.Command, false, false, false
	case outcome == "error":
		if !slices.ContainsFunc(v.failed, func(f security.TestCheck) bool { return f.Covers(*a.Check) }) {
			v.failed = append(v.failed, *a.Check)
		}
		v.last, v.dirty, v.denied, v.asked = a.Check.Command, false, false, false
	}
}

// problem, işin neden doğrulanmış sayılamayacağını modele (İngilizce) ve
// kullanıcıya (Türkçe) anlatır; sorun yoksa ikisi de boştur.
func (v *verification) problem() (model, user string) {
	if len(v.failed) > 0 {
		cmd := v.failed[len(v.failed)-1].Command
		model = "The last run of `" + cmd + "` in this session failed"
		user = "bu oturumda `" + cmd + "` en son çalıştığında başarısız oldu"
		if v.dirty {
			model += ", and it was not run again after the later file changes"
			user += " ve sonraki dosya değişikliklerinden sonra yeniden çalıştırılmadı"
		}
		return model, user
	}
	if v.dirty {
		return "Files were changed after the last run of `" + v.last + "`, so the result is not verified",
			"`" + v.last + "` en son çalıştıktan sonra dosyalar değişti; sonuç doğrulanmadı"
	}
	return "", ""
}

// restoreVerification, sürdürülen oturumun test durumunu geçmişten kurar;
// yoksa çökmeden önce düşen testler sürdürmede unutulurdu.
func (e *Engine) restoreVerification(msgs []llm.Message) {
	calls := map[string]llm.ToolCall{}
	for _, m := range msgs {
		for _, c := range m.ToolCalls {
			calls[c.ID] = c
		}
		c, ok := calls[m.ToolCallID]
		if m.Role != llm.RoleTool || !ok {
			continue
		}
		e.restoreUnapplied(c, m.Content)
		outcome := historyOutcome(m.Content)
		if outcome != "" {
			e.verify.observe(e.tools.Assess(c.Function.Name, c.Function.Arguments), outcome)
		}
	}
}

// historyOutcome, kayıtlı bir araç yanıtının sonucunu döner; "" çağrının
// çalışmadığını ya da sonucunun bilinmediğini gösterir. Hata satırı her zaman
// çıktının sonundadır (ardından yalnızca kısa notlar gelebilir), bu yüzden
// çıktının ortasında geçen "ERROR:" satırları sayılmaz.
func historyOutcome(content string) string {
	lines := strings.Split(strings.TrimSpace(content), "\n")
	for _, l := range lines[max(0, len(lines)-4):] {
		switch {
		case strings.HasPrefix(l, "ERROR: "):
			return "error"
		case strings.HasPrefix(l, "CANCELLED:"), strings.HasPrefix(l, "INTERRUPTED:"), strings.HasPrefix(l, "PERMISSION_DENIED:"):
			return ""
		}
	}
	return "ok"
}
