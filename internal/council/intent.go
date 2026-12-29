package council

import (
	"regexp"
	"strings"
	"unicode"
)

// IntentKind, kullanıcı mesajının ne istediğidir.
type IntentKind int

const (
	Talk    IntentKind = iota // tartışma sürsün
	Approve                   // kararları onayla
	Lock                      // planı kilitle
)

// Intent, ayrıştırılmış kullanıcı mesajıdır.
type Intent struct {
	Kind IntentKind
	IDs  []string // Approve: adı geçen kararlar; boş ve All değilse belirtilmemiş
	All  bool
}

var (
	idWord   = regexp.MustCompile(`^(k[0-9]{1,2})(['’]?\pL{1,3})?$`)
	lockText = map[string]bool{"planı kilitle": true, "plani kilitle": true, "lock plan": true, "lock the plan": true}
	yesText  = map[string]bool{"onayla": true, "onaylıyorum": true, "onayliyorum": true, "tamam": true, "kabul": true,
		"kabul ediyorum": true, "tamam böyle yapalım": true, "böyle yapalım": true, "approve": true}
)

// ParseIntent, mesajı modele sormadan yorumlar. Onay ve kilitleme geri
// dönüşü zor adımlar olduğu için yalnızca mesajın TAMAMI bilinen bir kalıba
// uyuyorsa tanınır: "k1 tamam ama k2 olmaz" ya da "onaylamıyorum" tartışmadır.
func ParseIntent(message string) Intent {
	words := strings.FieldsFunc(strings.ToLowerSpecial(unicode.TurkishCase, message), func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune(",.!", r)
	})
	if lockText[strings.Join(words, " ")] {
		return Intent{Kind: Lock}
	}
	in := Intent{Kind: Approve}
	var rest []string
	for i, w := range words {
		m := idWord.FindStringSubmatch(w)
		switch {
		case m != nil:
			in.IDs = append(in.IDs, m[1])
		case w == "ve" && len(in.IDs) > 0:
		case i == 0 && (w == "hepsi" || w == "hepsini"):
			in.All = true
		default:
			rest = append(rest, w)
		}
	}
	if !yesText[strings.Join(rest, " ")] || in.All && len(in.IDs) > 0 {
		return Intent{Kind: Talk}
	}
	return in
}
