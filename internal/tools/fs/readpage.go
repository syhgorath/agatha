package fs

import (
	"fmt"
	"strings"
)

// readPage, bir okumada modele gösterilecek satırları seçer. Küçük yerel
// modeller hiç görmedikleri dosyadan 10 satır istiyor, aradıkları işlevi orada
// bulamayıp aynı satırları yeniden okuyor: ölçümde yarım kalan 16 koşudaki 34
// kısa okumanın 33'ü düzeltilecek işlevi göstermedi. Bu yüzden sığan dosya
// bütün gösterilir, sığmayanda dar aralık iki yana büyütülür.
type readPage struct {
	first, last int        // istenen satırlar
	from, to    int        // gösterilebilecek satırlar
	lines       []pageLine // from'dan başlayarak
	head        []pageLine // dosyanın başı; dosya sığmıyorsa nil
	headBytes   int
	total       int
}

type pageLine struct {
	text     string
	expanded bool // satır başındaki tablar boşluk olarak gösterildi
}

// newReadPage, istenen aralığı hazırlar; 0 verilmemiş demektir. Sonu başından
// küçük aralıkta ("68. satırdan 20 satır" denmek istenir) son yok sayılır.
func newReadPage(start, end int) *readPage {
	p := &readPage{first: max(start, 1), last: end, head: []pageLine{}}
	if p.last < p.first {
		p.last = p.first + MaxReadLines - 1
	}
	p.last = min(p.last, p.first+MaxReadLines-1)
	extra := max(minReadLines-(p.last-p.first+1), 0)
	p.from = max(p.first-extra/2, 1)
	p.to = max(p.from+minReadLines-1, p.last)
	return p
}

func (p *readPage) add(line string) {
	p.total++
	if p.head == nil && (p.total < p.from || p.total > p.to) {
		return
	}
	shown := ExpandIndent(line)
	l := pageLine{expanded: shown != line}
	if len(shown) > MaxLineBytes {
		shown = shown[:MaxLineBytes] + " …(satır kırpıldı)"
	}
	l.text = fmt.Sprintf("%4d | %s\n", p.total, shown)
	if p.head != nil {
		p.head, p.headBytes = append(p.head, l), p.headBytes+len(l.text)
		if len(p.head) > MaxReadLines || p.headBytes > maxReadBytes {
			p.head = nil
		}
	}
	if p.total >= p.from && p.total <= p.to {
		p.lines = append(p.lines, l)
	}
}

// fit, gösterilecek satırların p.lines içindeki yerini döner: önce istenen
// satırlar, yer kalırsa sırayla sonrakiler ve öncekiler.
func (p *readPage) fit() (lo, hi int) {
	lo = min(p.first-p.from, len(p.lines))
	hi = lo
	size := 0
	take := func(i int) bool {
		if i < 0 || i >= len(p.lines) || size+len(p.lines[i].text) > maxReadBytes {
			return false
		}
		size += len(p.lines[i].text)
		return true
	}
	for hi <= p.last-p.from && take(hi) {
		hi++
	}
	if hi < min(p.last-p.from+1, len(p.lines)) {
		return lo, hi
	}
	for after, before := true, true; after || before; {
		if after = after && take(hi); after {
			hi++
		}
		if before = before && take(lo-1); before {
			lo--
		}
	}
	return lo, hi
}

func (p *readPage) String() string {
	shown, from := p.head, 1
	if p.head == nil {
		lo, hi := p.fit()
		shown, from = p.lines[lo:hi], p.from+lo
	}
	var b strings.Builder
	expanded := false
	for _, l := range shown {
		b.WriteString(l.text)
		expanded = expanded || l.expanded
	}
	if expanded {
		fmt.Fprintf(&b, "(satır başındaki tablar %d boşluk olarak gösterildi; edit_file'da girintiyi böyle boşlukla yazın, dosyanın kendi biçimine çevrilir)\n", TabWidth)
	}
	to := from + len(shown) - 1
	switch {
	case len(shown) == p.total || len(shown) == 0:
		fmt.Fprintf(&b, "(toplam %d satır)\n", p.total)
	case to < p.total:
		fmt.Fprintf(&b, "(toplam %d satır; %d-%d gösterildi, devamı için start_line=%d kullanın)\n", p.total, from, to, to+1)
	default:
		fmt.Fprintf(&b, "(toplam %d satır; %d-%d gösterildi)\n", p.total, from, to)
	}
	return b.String()
}
