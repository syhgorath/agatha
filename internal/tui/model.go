package tui

import (
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/charmbracelet/x/ansi"

	"github.com/syhgorath/agatha/internal/events/types"
	"github.com/syhgorath/agatha/internal/security"
)

const (
	minWidth, minHeight = 40, 12
	splitWidth          = 90 // daha darda paneller Tab ile değişir
	// cardGuard, kart belirdiğinde yazılmakta olan tuşların yanıt sayılmaması
	// için beklenen sessizliktir.
	cardGuard = 700 * time.Millisecond
)

// SGR renkleri.
const (
	bold, dim, red, green, yellow, cyan, reverse = "1", "2", "31", "32", "33", "36", "7"
)

// pane, kaydırılabilir bir paneldir. Aşağıdayken yeni satırları izler.
type pane struct {
	lines  []string // ekran genişliğine bölünmüş, renklendirilmiş
	top    int
	height int
	pinned bool // kullanıcı yukarı kaydırdı; izleme kapalı
}

func (p *pane) max() int { return max(0, len(p.lines)-p.height) }

func (p *pane) scroll(n int) {
	p.top = max(0, min(p.top+n, p.max()))
	p.pinned = p.top < p.max()
}

func (p *pane) set(lines []string, height int) {
	p.lines, p.height = lines, height
	if !p.pinned || p.top > p.max() {
		p.top = p.max()
		p.pinned = false
	}
}

func (p *pane) visible() []string {
	return p.lines[p.top:min(len(p.lines), p.top+p.height)]
}

// model, ekranın durumudur; yalnızca ekran döngüsü kullanır.
type model struct {
	hub   *Hub
	title string
	color bool

	width, height int
	version       int // çizilen Hub sürümü
	cachedWidth   int
	chat, term    pane
	focusTerm     bool
	state         types.State
	step          int

	running  bool
	stopping bool
	started  time.Time
	submit   func(prompt string)
	stop     func()

	input  []rune
	cursor int
	notice string

	card      *approval
	cardPane  pane
	cardSeen  int // kartın görülen son satırı
	cardRows  int // kart ekrandaysa içerik yüksekliği
	guard     time.Time
	draft     []rune
	editing   int // düzenlenen isteğin yeri; -1: yok
	responses []security.Response
}

func newModel(hub *Hub, title string, color bool) *model {
	return &model{hub: hub, title: title, color: color, version: -1, editing: -1, state: types.StateIdle}
}

// refresh, Hub'daki yenilikleri alır. Tuşlar her zaman en son çizilen karta
// uygulanır: kart yalnızca burada değişir ve ardından hemen çizilir.
func (m *model) refresh(now time.Time) {
	m.hub.mu.Lock()
	version, entries, term, pending := m.hub.version, m.hub.entries, m.hub.term, m.hub.pending
	m.state, m.step = m.hub.state, m.hub.step
	m.hub.mu.Unlock()
	// Dilimler yalnızca sona eklenerek büyür ya da yenileriyle değiştirilir;
	// eldeki uzunluk kilitsiz okunabilir.

	if pending != m.card {
		if m.card == nil {
			m.draft = m.input
		}
		m.card, m.cardPane, m.cardSeen = pending, pane{pinned: true}, 0
		m.editing, m.notice = -1, ""
		if pending != nil {
			m.setInput("")
			m.guard = now.Add(cardGuard)
		} else {
			m.setInput(string(m.draft))
			m.draft = nil
		}
	}

	bodyRows := m.height - 3 // başlık, girdi, yardım
	m.cardRows = 0
	if m.card != nil && m.fits() {
		m.cardPane.lines = m.cardLines()
		m.cardRows = min(len(m.cardPane.lines), max(3, bodyRows*3/5-2))
		m.cardPane.height = m.cardRows
		m.cardPane.top = min(m.cardPane.top, m.cardPane.max())
		m.cardSeen = max(m.cardSeen, m.cardPane.top+m.cardRows)
		bodyRows -= m.cardRows + 2 + len(m.question())
	}
	rows := max(0, bodyRows-2)
	left, right := m.paneWidths()
	if version != m.version || m.width != m.cachedWidth {
		m.version, m.cachedWidth = version, m.width
		m.chat.lines = m.chatLines(entries, left-4)
		m.term.lines = m.termLines(term, right-4)
	}
	m.chat.set(m.chat.lines, rows)
	m.term.set(m.term.lines, rows)
}

func (m *model) fits() bool { return m.width >= minWidth && m.height >= minHeight }

func (m *model) paneWidths() (left, right int) {
	if m.width < splitWidth {
		return m.width, m.width
	}
	return m.width / 2, m.width - m.width/2
}

func (m *model) setInput(s string) {
	m.input = []rune(s)
	m.cursor = len(m.input)
}

// handle, bir tuşu işler; true dönerse program kapanır.
func (m *model) handle(k key, now time.Time) (quit bool) {
	switch k.kind {
	case keyCtrlC:
		if m.running && !m.stopping {
			m.stopping = true
			m.notice = "Durduruluyor… (yeniden Ctrl-C: çık)"
			m.stop()
			return false
		}
		return true
	case keyCtrlD:
		return len(m.input) == 0 && !m.running
	case keyTab:
		m.focusTerm = !m.focusTerm
		return false
	case keyUp, keyDown, keyPgUp, keyPgDn:
		p := m.focused()
		n := map[keyKind]int{keyUp: -1, keyDown: 1, keyPgUp: -max(1, p.height-1), keyPgDn: max(1, p.height-1)}[k.kind]
		p.scroll(n)
		return false
	}
	if m.card != nil {
		if !m.fits() {
			return false // görünmeyen kart yanıtlanamaz
		}
		if now.Before(m.guard) {
			m.guard = now.Add(cardGuard)
			return false
		}
		if len(m.input) == 0 && k.kind == keyEnd {
			m.cardPane.scroll(len(m.cardPane.lines))
			return false
		}
		if len(m.input) == 0 && k.kind == keyHome {
			m.cardPane.scroll(-len(m.cardPane.lines))
			return false
		}
	}
	if k.kind == keyEnter {
		m.enter(now)
		return false
	}
	if k.kind == keyEsc {
		if m.editing >= 0 { // düzenlemeden vazgeç, karta dön
			m.editing, m.notice = -1, ""
			m.setInput("")
		}
		return false
	}
	m.edit(k)
	return false
}

func (m *model) focused() *pane {
	switch {
	case m.card != nil:
		return &m.cardPane
	case m.focusTerm:
		return &m.term
	}
	return &m.chat
}

func (m *model) enter(now time.Time) {
	text := strings.TrimSpace(string(m.input))
	m.notice = ""
	switch {
	case m.card != nil && m.editing >= 0:
		if text == "" {
			m.responses[m.editing] = security.Response{Verdict: security.VerdictDeny}
		} else {
			m.responses[m.editing] = security.Response{Verdict: security.VerdictEdit, Edited: text}
		}
		m.reply(m.responses)
	case m.card != nil:
		resp, edit, ok := ParseAnswer(text, m.card.reqs)
		m.setInput("")
		switch {
		case !ok:
			m.notice = "Geçersiz yanıt."
		case m.cardSeen < len(m.cardPane.lines) && grants(resp):
			m.notice = "Önce kartın tamamını gör: PgDn ya da End."
		case edit >= 0:
			m.editing, m.responses = edit, resp
			m.notice = fmt.Sprintf("[%d] düzenleniyor. Enter: bu haliyle onayla, boş: reddet, Esc: vazgeç", edit+1)
			m.setInput(m.card.reqs[edit].EditValue)
		default:
			m.reply(resp)
		}
	case text == "":
	case m.running:
		m.notice = "Önceki istek sürüyor; bitince Enter ile gönder (Ctrl-C: durdur)."
	default:
		m.setInput("")
		m.chat.pinned = false
		m.hub.add(entryUser, text)
		m.running, m.stopping, m.started = true, false, now
		m.submit(text)
	}
}

// grants, yanıtta en az bir onay olup olmadığını söyler.
func grants(resp []security.Response) bool {
	for _, r := range resp {
		if r.Verdict != security.VerdictDeny {
			return true
		}
	}
	return false
}

func (m *model) reply(resp []security.Response) {
	names := map[security.Verdict]string{security.VerdictApprove: "onaylandı", security.VerdictDeny: "reddedildi",
		security.VerdictSessionAllow: "oturum boyu onaylandı", security.VerdictEdit: "düzenlenip onaylandı"}
	for i, r := range resp {
		m.hub.Note(names[r.Verdict] + ": " + m.card.reqs[i].Summary)
	}
	select {
	case m.card.reply <- resp:
	default: // zaten yanıtlandı
	}
	m.editing = -1
	m.setInput("")
	m.hub.mu.Lock()
	if m.hub.pending == m.card {
		m.hub.pending = nil
		m.hub.version++
	}
	m.hub.mu.Unlock()
}

// edit, girdi satırını düzenler.
func (m *model) edit(k key) {
	switch k.kind {
	case keyText, keyPaste:
		add := []rune(k.text)
		m.input = append(m.input[:m.cursor:m.cursor], append(add, m.input[m.cursor:]...)...)
		m.cursor += len(add)
	case keyBackspace:
		if m.cursor > 0 {
			m.input = append(m.input[:m.cursor-1:m.cursor-1], m.input[m.cursor:]...)
			m.cursor--
		}
	case keyDelete:
		if m.cursor < len(m.input) {
			m.input = append(m.input[:m.cursor:m.cursor], m.input[m.cursor+1:]...)
		}
	case keyLeft:
		m.cursor = max(0, m.cursor-1)
	case keyRight:
		m.cursor = min(len(m.input), m.cursor+1)
	case keyHome:
		m.cursor = 0
	case keyEnd:
		m.cursor = len(m.input)
	case keyCtrlU:
		m.input, m.cursor = append([]rune(nil), m.input[m.cursor:]...), 0
	case keyCtrlW:
		i := m.cursor
		for i > 0 && unicode.IsSpace(m.input[i-1]) {
			i--
		}
		for i > 0 && !unicode.IsSpace(m.input[i-1]) {
			i--
		}
		m.input = append(m.input[:i:i], m.input[m.cursor:]...)
		m.cursor = i
	}
}

// view, tam m.height satır döner; hiçbiri m.width'ten geniş değildir.
func (m *model) view(now time.Time) []string {
	if !m.fits() {
		out := make([]string, max(m.height, 0))
		if len(out) > 0 {
			out[0] = ansi.Truncate("Pencereyi büyüt.", m.width, "")
		}
		return out
	}
	out := []string{m.header(now)}
	left, right := m.paneWidths()
	chat := func(w int) []string {
		return m.box("Sohbet", &m.chat, w, m.card == nil && !m.focusTerm, "")
	}
	term := func(w int) []string {
		return m.box("Terminal", &m.term, w, m.card == nil && m.focusTerm, "")
	}
	switch {
	case m.width >= splitWidth:
		l, r := chat(left), term(right)
		for i := range l {
			out = append(out, l[i]+r[i])
		}
	case m.focusTerm:
		out = append(out, term(m.width)...)
	default:
		out = append(out, chat(m.width)...)
	}
	if m.card != nil {
		left := m.card.deadline.Sub(now).Round(time.Second)
		title := fmt.Sprintf("ONAY GEREKİYOR · kalan %02d:%02d", int(max(left, 0).Minutes()), int(max(left, 0).Seconds())%60)
		if now.After(m.card.warnAt) {
			title += " ⚠ süre dolunca oturum duraklatılır"
		}
		out = append(out, m.box(title, &m.cardPane, m.width, true, yellow)...)
		for _, l := range m.question() {
			out = append(out, m.paint(yellow, m.fit(l, m.width)))
		}
	}
	return append(out, m.inputLine(), m.paint(dim, m.fit(m.help(), m.width)))
}

func (m *model) header(now time.Time) string {
	state := "hazır"
	if m.running {
		state = map[types.State]string{types.StateThinking: "düşünüyor", types.StateExecuting: "çalıştırıyor",
			types.StateWaitingApproval: "onay bekliyor"}[m.state]
		if state == "" {
			state = "çalışıyor"
		}
		if m.card != nil {
			state = "onay bekliyor" // alt ajanın onayı da olabilir
		}
		state = fmt.Sprintf("%s · adım %d · %s", state, m.step, now.Sub(m.started).Round(time.Second))
	}
	room := m.width - ansi.StringWidth(state) - 3
	return m.paint(reverse, " "+m.fit(Visible(m.title), max(room, 0))+" "+ansi.Truncate(state, m.width-3, "")+" ")
}

func (m *model) help() string {
	switch {
	case m.notice != "":
		return m.notice
	case m.card != nil:
		return "Enter: yanıtla · PgUp/PgDn/Home/End: kartı kaydır · Ctrl-C: isteği durdur"
	case m.running:
		return "Tab: panel · PgUp/PgDn: kaydır · Ctrl-C: durdur"
	}
	return "Enter: gönder · Tab: panel · PgUp/PgDn: kaydır · Ctrl-C: çık"
}

// question, kartın altındaki soru satırlarıdır.
func (m *model) question() []string {
	if m.editing >= 0 {
		return []string{"Yeni hali:"}
	}
	return m.wrap(strings.TrimSuffix(strings.TrimSpace(Prompt(m.card.reqs)), " >"), m.width)
}

// inputLine, girdiyi imleç görünür kalacak şekilde kaydırarak çizer.
func (m *model) inputLine() string {
	show := func(r []rune) string {
		return strings.ReplaceAll(cells(strings.ReplaceAll(string(r), "\n", "⏎")), "\t", " ")
	}
	before, at, after := show(m.input[:m.cursor]), " ", ""
	if m.cursor < len(m.input) {
		at, after = show(m.input[m.cursor:m.cursor+1]), show(m.input[m.cursor+1:])
	}
	room := m.width - 3 - ansi.StringWidth(at)
	if w := ansi.StringWidth(before); w > room {
		before = ansi.TruncateLeft(before, w-room+1, "…")
	}
	after = ansi.Truncate(after, max(0, room-ansi.StringWidth(before)), "")
	line := "> " + before
	if m.color {
		line += m.paint(reverse, at)
	} else {
		line += "\x1b[7m" + at + "\x1b[0m" // imleç renksiz kipte de görünmeli
	}
	return line + after
}

func (m *model) box(title string, p *pane, w int, active bool, color string) []string {
	more := ""
	if below := len(p.lines) - p.top - p.height; below > 0 {
		more = fmt.Sprintf(" ↓ %d satır daha ", below)
	}
	title = ansi.Truncate(" "+title+" ", max(0, w-4-ansi.StringWidth(more)), "")
	head := title
	if active {
		head = m.paint(bold, title)
	}
	line := func(s string) string { return m.paint(color, s) }
	out := []string{line("┌─") + head + line(strings.Repeat("─", max(0, w-3-ansi.StringWidth(title)))+"┐")}
	rows := p.visible()
	for i := range p.height {
		text := ""
		if i < len(rows) {
			text = rows[i]
		}
		out = append(out, line("│")+" "+m.fit(text, w-4)+" "+line("│"))
	}
	return append(out, line("└"+strings.Repeat("─", max(0, w-2-ansi.StringWidth(more)))+more+"┘"))
}

func (m *model) chatLines(entries []entry, w int) []string {
	style := map[entryKind][2]string{entryUser: {"❯ ", cyan}, entryAnswer: {"", ""}, entryTool: {"⚙ ", dim}, entryNote: {"· ", dim}, entryWarn: {"⚠ ", yellow}}
	var out []string
	for _, e := range entries {
		if e.kind == entryUser && len(out) > 0 {
			out = append(out, "")
		}
		st := style[e.kind]
		for i, l := range strings.Split(strings.TrimSpace(e.text), "\n") {
			prefix := st[0]
			if i > 0 {
				prefix = strings.Repeat(" ", ansi.StringWidth(st[0]))
			}
			for _, part := range m.wrap(prefix+Visible(l), w) {
				out = append(out, m.paint(st[1], part))
			}
		}
	}
	return out
}

func (m *model) termLines(term []string, w int) []string {
	var out []string
	for _, l := range term {
		color := ""
		if strings.HasPrefix(l, "$ ") || strings.Contains(l, " │ $ ") {
			color = cyan
		}
		for _, part := range m.wrap(Visible(l), w) {
			out = append(out, m.paint(color, part))
		}
	}
	return out
}

func (m *model) cardLines() []string {
	var out []string
	for _, l := range CardLines(m.card.reqs) {
		color := ""
		switch t := strings.TrimPrefix(l, "      "); {
		case t == l:
			color = bold
		case strings.HasPrefix(t, "+"):
			color = green
		case strings.HasPrefix(t, "-"):
			color = red
		}
		for _, part := range m.wrap(l, m.width-4) {
			out = append(out, m.paint(color, part))
		}
	}
	return out
}

// wrap, satırı kısaltmadan w genişliğine böler.
func (m *model) wrap(s string, w int) []string {
	return strings.Split(ansi.Wrap(cells(s), max(w, 1), ""), "\n")
}

// cells, sekmeleri boşluğa çevirir ve satırı bozabilecek kalan kontrol
// karakterlerini görünür yapar.
func cells(s string) string { return Visible(strings.ReplaceAll(s, "\t", "    ")) }

// fit, metni tam w hücreye kısaltır ya da doldurur.
func (m *model) fit(s string, w int) string {
	s = ansi.Truncate(s, w, "…")
	return s + strings.Repeat(" ", max(0, w-ansi.StringWidth(s)))
}

func (m *model) paint(sgr, s string) string {
	if !m.color || sgr == "" || s == "" {
		return s
	}
	return "\x1b[" + sgr + "m" + s + "\x1b[0m"
}
