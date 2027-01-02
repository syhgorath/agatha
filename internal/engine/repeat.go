package engine

import (
	"regexp"
	"strings"
)

// Aynı çağrıyı aynı sonuçla yineleyen model ilerlemez, yalnızca adım ve token
// harcar; başarısız tekrarlar zaten ayrıca durdurulur. Çıktı yine verilir:
// eskisi bağlamdan budanmış olabilir. Not kısa tutulur, her tekrarda eklenir. Fikir DeepSeek Harness'ten (MIT).
const msgSuccessRepeat = "NOTE: same call, same result as before; nothing changed in between. Do not run it again: take the next step or give the final answer."

// repeats, başarılı çağrıların son sonucudur (çağrı → çıktı).
type repeats map[string]string

// runTimes, test çıktısında her koşuda değişen süre ve önbellek bilgisidir.
var runTimes = regexp.MustCompile(`\(cached\)|\b\d+(?:\.\d+)?m?s\b`)

// observe, başarılı bir çağrıyı işler; öncekinin aynısıysa modele eklenecek
// notu döner. Çalışma alanını değiştirmiş olabilecek bir çağrı öbür
// çağrıların sonucunu geçersizleştirir; test koşusu değiştirmiş sayılmaz.
func (r *repeats) observe(cs *callState) string {
	key := callKey(cs.call)
	out := strings.Join(strings.Fields(runTimes.ReplaceAllString(cs.output, "")), " ")
	last, seen := (*r)[key]
	if *r == nil || cs.mutating && cs.assess.Check == nil {
		*r = repeats{}
	}
	(*r)[key] = out
	if !seen || last != out {
		return ""
	}
	return "\n" + msgSuccessRepeat
}
