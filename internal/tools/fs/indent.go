package fs

import (
	"path/filepath"
	"slices"
	"strings"
)

// TabWidth, girinti tablarının kaç boşluk sayıldığıdır (sekme durakları).
//
// Neden: Gerçek bir modelle (qwen3:8b, Ollama) denemede model, read_file
// çıktısında gördüğü girinti tabını edit_file argümanına `\t` kaçışı yerine
// çıplak tab karakteri olarak yazdı. Çıplak tab JSON dizgisinde geçersizdir;
// Ollama araç çağrısını hata vermeden attı ve yanıt boş geldi. Talimatla
// düzelmedi. Bu yüzden model girinti tabını hiç görmez: read_file onları
// boşluk olarak gösterir, edit_file de boşluklu girintiyi dosyanın kendi
// biçimine (tab ya da boşluk) geri çevirir.
const TabWidth = 4

// splitIndent, satırı baştaki boşluk/tab ve geri kalanı olarak ayırır.
func splitIndent(line string) (indent, rest string) {
	i := 0
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	return line[:i], line[i:]
}

// indentWidth, girintinin sekme duraklarıyla genişliğidir.
func indentWidth(indent string) int {
	w := 0
	for _, c := range indent {
		if c == '\t' {
			w += TabWidth - w%TabWidth
		} else {
			w++
		}
	}
	return w
}

// ExpandIndent, satır başındaki tabları boşluğa çevirir; satırın geri kalanı
// (ör. satır içi hizalama tabları) olduğu gibi kalır.
func ExpandIndent(line string) string {
	indent, rest := splitIndent(line)
	if !strings.Contains(indent, "\t") {
		return line
	}
	return strings.Repeat(" ", indentWidth(indent)) + rest
}

// renderIndent, genişliği dosyanın biçiminde yazar.
func renderIndent(width int, tabs bool) string {
	if !tabs {
		return strings.Repeat(" ", width)
	}
	return strings.Repeat("\t", width/TabWidth) + strings.Repeat(" ", width%TabWidth)
}

// tabStyle, girintinin tab ile yazılıp yazılmayacağını seçer: önce
// değiştirilen bölgeye, sonra tüm dosyaya, en son dosya türüne bakar.
func tabStyle(path string, region, all []string) bool {
	for _, lines := range [][]string{region, all} {
		tabs, spaces := 0, 0
		for _, l := range lines {
			indent, rest := splitIndent(l)
			if indent == "" || strings.TrimSpace(rest) == "" {
				continue
			}
			if indent[0] == '\t' {
				tabs++
			} else {
				spaces++
			}
		}
		if tabs+spaces > 0 {
			return tabs >= spaces
		}
	}
	base := filepath.Base(path)
	return filepath.Ext(base) == ".go" || filepath.Ext(base) == ".mk" || base == "Makefile" || base == "makefile" || base == "GNUmakefile"
}

// reindent, metnin satır girintilerini dosyanın biçimine çevirir. skipFirst,
// ilk satırın bir satırın ortasından başladığını (girintisi olmadığını) söyler.
// Yalnızca girintinin biçimi değişir, genişliği ve satırın geri kalanı aynı kalır.
func reindent(text string, tabs, skipFirst bool) string {
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		if i == 0 && skipFirst {
			continue
		}
		cr := strings.HasSuffix(l, "\r")
		l = strings.TrimSuffix(l, "\r")
		indent, rest := splitIndent(l)
		if indent != "" {
			l = renderIndent(indentWidth(indent), tabs) + rest
		}
		if cr {
			l += "\r"
		}
		lines[i] = l
	}
	return strings.Join(lines, "\n")
}

// dedent, dolu satırların ortak girintisini kaldırır; girintiler boşluğa çevrilir.
func dedent(text string) string {
	lines := strings.Split(text, "\n")
	common := -1
	for i, l := range lines {
		lines[i] = ExpandIndent(l)
		if indent, rest := splitIndent(lines[i]); rest != "" && (common < 0 || len(indent) < common) {
			common = len(indent)
		}
	}
	for i, l := range lines {
		lines[i] = l[min(len(l), max(common, 0)):]
	}
	return strings.Join(lines, "\n")
}

// textLines, metni satırlara böler; sondaki tek satır sonu boş satır sayılmaz.
func textLines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	lines := strings.Split(s, "\n")
	if len(lines) > 1 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// sameLine, iki satırın girinti genişliği ve içerikçe aynı olduğunu söyler
// (sondaki boşluk ve \r sayılmaz; yalnızca boşluktan oluşan satırlar eşittir).
func sameLine(fileLine, want string) bool {
	fi, fr := splitIndent(strings.TrimRight(fileLine, " \t\r"))
	wi, wr := splitIndent(strings.TrimRight(want, " \t\r"))
	if fr == "" || wr == "" {
		return fr == wr
	}
	return fr == wr && indentWidth(fi) == indentWidth(wi)
}

// span, dosyada at satırından başlayan n satırdır.
type span struct{ at, n int }

// matchIndented, want satırlarının dosyada (girinti genişliğine göre) geçtiği
// yerleri döner.
func matchIndented(lines, want []string) []span {
	var out []span
	for i := 0; i+len(want) <= len(lines); i++ {
		ok := true
		for j, w := range want {
			if !sameLine(lines[i+j], w) {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, span{i, len(want)})
		}
	}
	return out
}

// matchIgnoringBlanks, want'ın dolu satırlarının dosyada art arda (aralarında
// yalnızca boş satırlar olabilir) geçtiği yerleri döner.
func matchIgnoringBlanks(lines, want []string) []span {
	blank := func(l string) bool { return strings.TrimSpace(l) == "" }
	var at []int // dosyanın dolu satırları
	for i, l := range lines {
		if !blank(l) {
			at = append(at, i)
		}
	}
	want = slices.DeleteFunc(slices.Clone(want), blank)
	var out []span
	for i := 0; len(want) > 0 && i+len(want) <= len(at); i++ {
		ok := true
		for j, w := range want {
			if ok = sameLine(lines[at[i+j]], w); !ok {
				break
			}
		}
		if ok {
			out = append(out, span{at[i], at[i+len(want)-1] - at[i] + 1})
		}
	}
	return out
}
