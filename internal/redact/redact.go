// Package redact, LLM'e giden bağlamdaki gizli bilgileri (özel anahtar
// blokları, API anahtarları, Bearer token'lar, .env sırları) maskeler.
//
// Faz 2a'da araç çıktıları bütün halinde gelir ve DOTALL düzenli ifadelerle
// tek seferde taranır. PTY akışı (Faz 2b) parça parça geleceği için orada
// docs/architecture/02-security-and-tool-contracts.md §4'teki en az 4 KB'lık
// kayan blok tamponu kullanılacaktır.
package redact

import (
	"regexp"
	"sort"
	"strings"
)

// Replacement, maskelenen değerin yerine yazılan etikettir.
const Replacement = "[REDACTED_SECRET]"

// minLiteralLen, birebir maskelenecek bilinen bir sırrın en kısa uzunluğudur.
// Daha kısa değerler (ör. "1") her yerde eşleşip metni bozacağı için alınmaz.
const minLiteralLen = 8

type rule struct {
	re *regexp.Regexp
	// keep, eşleşmenin korunacak önek alt grubudur (0: tümü maskelenir).
	// Örneğin "API_KEY=" kalır, yalnızca değer maskelenir.
	keep int
}

var rules = []rule{
	// Özel anahtar blokları; kesilmiş (END satırı olmayan) bloklar sona kadar maskelenir.
	{re: regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY( BLOCK)?-----.*?-----END [A-Z0-9 ]*PRIVATE KEY( BLOCK)?-----`)},
	{re: regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY( BLOCK)?-----.*`)},

	// Bilinen token biçimleri.
	{re: regexp.MustCompile(`\bsk-(?:proj-|ant-[a-z0-9]+-)?[A-Za-z0-9_\-]{20,}`)},               // OpenAI / Anthropic
	{re: regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{30,}`)},                                    // GitHub
	{re: regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{40,}`)},                                  // GitHub ince taneli
	{re: regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},                                   // AWS erişim anahtarı
	{re: regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9-]{10,}`)},                                 // Slack
	{re: regexp.MustCompile(`\bAIza[0-9A-Za-z_\-]{35}`)},                                        // Google API
	{re: regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`)}, // JWT

	// Authorization başlıkları.
	{re: regexp.MustCompile(`(?i)(\bbearer\s+)[A-Za-z0-9\-._~+/]{8,}=*`), keep: 1},
	{re: regexp.MustCompile(`(?i)(\bauthorization\s*[:=]\s*(?:basic|token)\s+)[A-Za-z0-9\-._~+/]{8,}=*`), keep: 1},

	// .env / shell tarzı atamalar: yalnızca BÜYÜK harfli ortam değişkeni adları;
	// satır başında olması gerekmez ("export X=..", "env X=.. cmd", tek satırlık özetler).
	// Kaynak koddaki "apiKey := ..." gibi küçük harfli adlar bilerek dışarıda bırakılır.
	{re: regexp.MustCompile(`(\b[A-Z0-9_]*(?:SECRET|TOKEN|PASSWORD|PASSWD|API_?KEY|PRIVATE_KEY|ACCESS_KEY|CREDENTIALS?)[A-Z0-9_]*[ \t]*[=:][ \t]*["']?)[^\s"'#]+`), keep: 1},

	// AWS paylaşılan kimlik dosyası (~/.aws/credentials) küçük harfli anahtarlar kullanır.
	{re: regexp.MustCompile(`(?i)(\baws_(?:secret_access_key|session_token)[ \t]*[=:][ \t]*)\S+`), keep: 1},

	// JSON alanları: "password": "...".
	{re: regexp.MustCompile(`(?i)("[a-z0-9_\-]*(?:secret|token|password|passwd|api_?key|private_key|access_key)[a-z0-9_\-]*"\s*:\s*")[^"]+`), keep: 1},
}

// Redactor, kurallara ek olarak birebir bilinen sırları (ör. ortamdaki API
// anahtarının değeri) da maskeler.
type Redactor struct {
	literals []string
}

// New, verilen bilinen sırları da maskeleyen bir Redactor döner. Boş ve çok
// kısa değerler yok sayılır.
func New(knownSecrets ...string) *Redactor {
	r := &Redactor{}
	for _, s := range knownSecrets {
		if len(s) >= minLiteralLen {
			r.literals = append(r.literals, s)
		}
	}
	// Uzun değerler önce: biri diğerinin alt dizgisiyse kısmi maske kalmasın.
	sort.Slice(r.literals, func(i, j int) bool { return len(r.literals[i]) > len(r.literals[j]) })
	return r
}

// Redact, s içindeki sırları maskeler ve kaç maskeleme yapıldığını döner.
// nil Redactor yalnızca kuralları uygular.
func (r *Redactor) Redact(s string) (string, int) {
	count := 0
	if r != nil {
		for _, lit := range r.literals {
			if n := strings.Count(s, lit); n > 0 {
				count += n
				s = strings.ReplaceAll(s, lit, Replacement)
			}
		}
	}
	for _, ru := range rules {
		s = ru.re.ReplaceAllStringFunc(s, func(m string) string {
			if strings.Contains(m, Replacement) {
				return m // zaten maskelenmiş (ör. bilinen sır olarak)
			}
			count++
			if ru.keep == 0 {
				return Replacement
			}
			sub := ru.re.FindStringSubmatch(m)
			return sub[ru.keep] + Replacement
		})
	}
	return s, count
}
