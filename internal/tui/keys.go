package tui

import (
	"bytes"
	"unicode"
	"unicode/utf8"
)

// keyKind, bir tuş olayının türüdür.
type keyKind int

const (
	keyText  keyKind = iota // yazılan karakterler
	keyPaste                // yapıştırılan metin (satır sonları korunur)
	keyEnter
	keyBackspace
	keyDelete
	keyLeft
	keyRight
	keyUp
	keyDown
	keyHome
	keyEnd
	keyPgUp
	keyPgDn
	keyTab
	keyEsc
	keyCtrlC
	keyCtrlD
	keyCtrlU
	keyCtrlW
)

type key struct {
	kind keyKind
	text string
}

var (
	pasteStart = []byte("\x1b[200~")
	pasteEnd   = []byte("\x1b[201~")
)

var controlKeys = map[byte]keyKind{
	'\r': keyEnter, '\n': keyEnter, 0x7f: keyBackspace, 0x08: keyBackspace, '\t': keyTab,
	0x01: keyHome, 0x05: keyEnd, 0x03: keyCtrlC, 0x04: keyCtrlD, 0x15: keyCtrlU, 0x17: keyCtrlW,
}

var escapeKeys = map[string]keyKind{
	"A": keyUp, "B": keyDown, "C": keyRight, "D": keyLeft, "H": keyHome, "F": keyEnd,
	"1~": keyHome, "7~": keyHome, "4~": keyEnd, "8~": keyEnd, "3~": keyDelete, "5~": keyPgUp, "6~": keyPgDn,
}

// keyParser, terminalden gelen baytları tuşlara çevirir. Bölünmüş gelen
// diziler ve karakterler sonraki parçayla tamamlanır.
type keyParser struct{ buf []byte }

func (p *keyParser) feed(chunk []byte) []key {
	p.buf = append(p.buf, chunk...)
	var out []key
	for len(p.buf) > 0 {
		k, n := parseKey(p.buf)
		if n == 0 {
			break // eksik; devamı beklenir
		}
		p.buf = p.buf[n:]
		if k != nil {
			if last := len(out) - 1; k.kind == keyText && last >= 0 && out[last].kind == keyText {
				out[last].text += k.text
			} else {
				out = append(out, *k)
			}
		}
	}
	return out
}

// parseKey, baştaki tuşu ve kapladığı baytı döner. 0: veri eksik; nil tuş:
// tanınmayan dizi, atlanır.
func parseKey(b []byte) (*key, int) {
	if bytes.HasPrefix(b, pasteStart) {
		i := bytes.Index(b, pasteEnd)
		if i < 0 {
			return nil, 0
		}
		text := bytes.ReplaceAll(b[len(pasteStart):i], []byte("\r\n"), []byte("\n"))
		text = bytes.ReplaceAll(text, []byte("\r"), []byte("\n"))
		return &key{keyPaste, string(text)}, i + len(pasteEnd)
	}
	if b[0] == 0x1b {
		if len(b) == 1 {
			return &key{kind: keyEsc}, 1
		}
		if b[1] != '[' && b[1] != 'O' {
			return nil, 2 // Alt+tuş
		}
		for i := 2; i < len(b); i++ {
			if b[i] >= 0x40 && b[i] <= 0x7e {
				if kind, ok := escapeKeys[string(b[2:i+1])]; ok {
					return &key{kind: kind}, i + 1
				}
				return nil, i + 1
			}
		}
		if len(b) > 32 {
			return nil, len(b)
		}
		return nil, 0
	}
	if kind, ok := controlKeys[b[0]]; ok {
		return &key{kind: kind}, 1
	}
	if !utf8.FullRune(b) {
		return nil, 0
	}
	r, n := utf8.DecodeRune(b)
	if r == utf8.RuneError || unicode.IsControl(r) {
		return nil, n
	}
	return &key{keyText, string(r)}, n
}
