package daemon

import (
	"strings"
	"unicode"
)

var plain = strings.NewReplacer("ç", "c", "ğ", "g", "ı", "i", "ö", "o", "ş", "s", "ü", "u")

// fold, aramada büyük/küçük harfi ve Türkçe harf işaretlerini eşitler: "gorev",
// "GÖREV" ve "görev" aynıdır. macOS'un ayrık yazdığı dosya adları da (o + ¨) tutar.
func fold(s string) string {
	return plain.Replace(strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) {
			return -1
		}
		return r
	}, strings.ToLower(s)))
}

// matches, aranan kelimelerin hepsinin alanlardan birinde geçtiğini söyler.
func matches(words []string, fields ...string) bool {
	text := fold(strings.Join(fields, "\n"))
	for _, w := range words {
		if !strings.Contains(text, w) {
			return false
		}
	}
	return true
}
