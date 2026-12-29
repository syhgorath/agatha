package redact

import (
	"regexp"
	"strings"
)

// maxStreamLine, satır sonu gelmeden bekletilen en fazla bayttır. Daha uzun
// satırın geri kalanı gösterilmez: ortadan bölmek bir sırrı da bölebilirdi.
const maxStreamLine = 64 << 10

var (
	keyBegin = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY( BLOCK)?-----`)
	keyEnd   = regexp.MustCompile(`-----END [A-Z0-9 ]*PRIVATE KEY( BLOCK)?-----`)
)

// Stream, parça parça gelen terminal çıktısını satır satır maskeler. Bir sır
// iki parçaya bölünmüş gelebileceği için yalnızca tamamlanmış satırlar
// verilir; çok satırlı özel anahtarlar END satırına kadar gizlenir.
type Stream struct {
	Redactor *Redactor
	pending  strings.Builder
	overflow bool // satır sınırı aştı; sonuna kadar atılıyor
	inKey    bool
}

// Write, tamamlanan satırları maskelenmiş olarak döner.
func (s *Stream) Write(chunk string) []string {
	var out []string
	for {
		i := strings.IndexByte(chunk, '\n')
		if i < 0 {
			s.hold(chunk)
			return out
		}
		s.hold(chunk[:i])
		out = append(out, s.line()...)
		chunk = chunk[i+1:]
	}
}

// Flush, komut bitince yarım kalan satırı verir ve durumu sıfırlar.
func (s *Stream) Flush() []string {
	var out []string
	if s.pending.Len() > 0 || s.overflow {
		out = s.line()
	}
	s.inKey = false
	return out
}

func (s *Stream) hold(text string) {
	if s.overflow {
		return
	}
	if s.pending.Len()+len(text) > maxStreamLine {
		s.pending.Reset()
		s.overflow = true
		return
	}
	s.pending.WriteString(text)
}

func (s *Stream) line() []string {
	text := s.pending.String()
	s.pending.Reset()
	if s.overflow {
		s.overflow = false
		if s.inKey {
			return nil
		}
		return []string{"(çok uzun satır gösterilmedi)"}
	}
	if s.inKey {
		loc := keyEnd.FindStringIndex(text)
		if loc == nil {
			return nil
		}
		s.inKey = false
		if text = text[loc[1]:]; strings.TrimSpace(text) == "" {
			return nil
		}
	}
	if all := keyBegin.FindAllStringIndex(text, -1); all != nil {
		s.inKey = !keyEnd.MatchString(text[all[len(all)-1][1]:])
	}
	text, _ = s.Redactor.Redact(text)
	return []string{text}
}
