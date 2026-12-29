package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/syhgorath/agatha/internal/events"
	"github.com/syhgorath/agatha/internal/events/types"
	"github.com/syhgorath/agatha/internal/security"
)

func kinds(keys []key) string {
	var out []string
	for _, k := range keys {
		out = append(out, fmt.Sprintf("%d:%s", k.kind, k.text))
	}
	return strings.Join(out, " ")
}

// Tuşlar hangi noktadan bölünmüş gelirse gelsin aynı okunur.
func TestKeysSurviveSplitReads(t *testing.T) {
	in := "çay\r\x1b[5~\x1b[200~a\r\nb\x1b[201~\x7f\x1b[99;9X\x03"
	want := kinds([]key{{keyText, "çay"}, {kind: keyEnter}, {kind: keyPgUp}, {keyPaste, "a\nb"}, {kind: keyBackspace}, {kind: keyCtrlC}})
	if got := kinds((&keyParser{}).feed([]byte(in))); got != want {
		t.Fatalf("whole: %s", got)
	}
	for cut := 1; cut < len(in); cut++ {
		if in[cut-1] == 0x1b {
			continue // tek başına gelen ESC, Esc tuşudur
		}
		p := &keyParser{}
		got := append(p.feed([]byte(in[:cut])), p.feed([]byte(in[cut:]))...)
		merged := got[:0:0]
		for _, k := range got {
			if n := len(merged); k.kind == keyText && n > 0 && merged[n-1].kind == keyText {
				merged[n-1].text += k.text
				continue
			}
			merged = append(merged, k)
		}
		if kinds(merged) != want {
			t.Fatalf("cut %d: %s", cut, kinds(merged))
		}
	}
	if got := kinds((&keyParser{}).feed([]byte{0x1b})); got != kinds([]key{{kind: keyEsc}}) {
		t.Fatal(got)
	}
}

// rig, ekran döngüsü olmadan sürülen bir kokpittir.
type rig struct {
	*testing.T
	m    *model
	now  time.Time
	sent []string
	stop int
}

func newRig(t *testing.T, w, h int) *rig {
	r := &rig{T: t, m: newModel(NewHub(25*time.Minute, 30*time.Minute), "Agatha · test", false), now: time.Now()}
	r.m.width, r.m.height = w, h
	r.m.submit = func(p string) { r.sent = append(r.sent, p) }
	r.m.stop = func() { r.stop++ }
	r.m.refresh(r.now)
	return r
}

func (r *rig) keys(ks ...key) {
	for _, k := range ks {
		r.m.handle(k, r.now)
	}
	r.m.refresh(r.now)
}

func (r *rig) typeLine(s string) { r.keys(key{keyText, s}, key{kind: keyEnter}) }

func (r *rig) screen() string { return strings.Join(r.m.view(r.now), "\n") }

// ask, bir onay isteği açar ve kart çizilene kadar bekler.
func (r *rig) ask(ctx context.Context, reqs ...security.ApprovalRequest) chan string {
	r.Helper()
	out := make(chan string, 1)
	go func() {
		resp, err := r.m.hub.Approve(ctx, reqs)
		out <- fmt.Sprint(resp, err)
	}()
	for r.m.card == nil {
		time.Sleep(time.Millisecond)
		r.m.refresh(r.now)
	}
	return out
}

func result(t *testing.T, c chan string) string {
	t.Helper()
	select {
	case s := <-c:
		return s
	case <-time.After(5 * time.Second):
		t.Fatal("the approval was not answered")
		return ""
	}
}

func pendingStill(t *testing.T, c chan string, why string) {
	t.Helper()
	select {
	case s := <-c:
		t.Fatalf("%s: answered with %s", why, s)
	case <-time.After(20 * time.Millisecond):
	}
}

// Kart belirdiği anda yazılmakta olan tuşlar onay sayılmaz; yazılan taslak kaybolmaz.
func TestCardIgnoresKeysTypedBeforeItAppeared(t *testing.T) {
	r := newRig(t, 100, 30)
	r.keys(key{keyText, "sonraki me"})
	got := r.ask(context.Background(), security.ApprovalRequest{Summary: "edit_file a.go"})
	r.typeLine("s")
	pendingStill(t, got, "keys in flight")
	r.now = r.now.Add(cardGuard - time.Millisecond)
	r.typeLine("a") // yazmayı bırakmadıkça süre uzar
	r.now = r.now.Add(cardGuard - time.Millisecond)
	r.typeLine("a")
	pendingStill(t, got, "still typing")
	r.now = r.now.Add(cardGuard)
	r.typeLine("a")
	if s := result(t, got); !strings.Contains(s, "approve") {
		t.Fatal(s)
	}
	r.m.refresh(r.now)
	if string(r.m.input) != "sonraki me" {
		t.Fatalf("draft = %q", string(r.m.input))
	}
}

// Tamamı görülmemiş kart onaylanamaz ama reddedilebilir.
func TestCardMustBeSeenBeforeApproval(t *testing.T) {
	long := security.ApprovalRequest{Summary: "edit_file a.go", Detail: strings.Repeat("+satır\n", 200) + "+SON SATIR"}
	r := newRig(t, 100, 30)
	got := r.ask(context.Background(), long)
	r.now = r.now.Add(cardGuard)
	r.typeLine("a")
	pendingStill(t, got, "unseen card")
	if s := r.screen(); !strings.Contains(s, "Önce kartın tamamını gör") || !strings.Contains(s, "satır daha") || strings.Contains(s, "SON SATIR") {
		t.Fatal(s)
	}
	r.keys(key{kind: keyEnd})
	if !strings.Contains(r.screen(), "SON SATIR") {
		t.Fatal(r.screen())
	}
	r.typeLine("a")
	if s := result(t, got); !strings.Contains(s, "approve") {
		t.Fatal(s)
	}
	got = r.ask(context.Background(), long)
	r.now = r.now.Add(cardGuard)
	r.typeLine("d")
	if s := result(t, got); !strings.Contains(s, "deny") {
		t.Fatal(s)
	}
}

// Pencere kartı gösteremeyecek kadar küçükse yanıt alınmaz.
func TestInvisibleCardCannotBeAnswered(t *testing.T) {
	r := newRig(t, 100, 30)
	got := r.ask(context.Background(), security.ApprovalRequest{Summary: "x"})
	r.now = r.now.Add(cardGuard)
	r.m.width, r.m.height = 30, 8
	r.m.refresh(r.now)
	r.typeLine("a")
	pendingStill(t, got, "small window")
	r.m.width, r.m.height = 100, 30
	r.m.refresh(r.now)
	r.typeLine("a")
	result(t, got)
}

func TestCardEditAndBatch(t *testing.T) {
	r := newRig(t, 120, 30)
	reqs := []security.ApprovalRequest{{Summary: "edit_file a"}, {Summary: "bash", EditValue: "go test ./x"}}
	got := r.ask(context.Background(), reqs...)
	r.now = r.now.Add(cardGuard)
	r.typeLine("9")
	if !strings.Contains(r.screen(), "Geçersiz yanıt") {
		t.Fatal(r.screen())
	}
	r.typeLine("e2")
	r.keys(key{kind: keyEsc})
	r.typeLine("e2")
	r.keys(key{kind: keyBackspace}, key{keyText, "..."}, key{kind: keyEnter})
	if s := result(t, got); s != "[{approve } {user_edited go test ./...}] <nil>" {
		t.Fatal(s)
	}
	got = r.ask(context.Background(), reqs...)
	r.now = r.now.Add(cardGuard)
	r.typeLine("e2")
	r.keys(key{kind: keyCtrlU}, key{kind: keyEnter})
	if s := result(t, got); !strings.HasPrefix(s, "[{approve } {deny }]") {
		t.Fatal(s)
	}
}

func TestApprovalTimeoutAndCancel(t *testing.T) {
	h := NewHub(time.Millisecond, 20*time.Millisecond)
	if _, err := h.Approve(context.Background(), nil); !errors.Is(err, security.ErrApprovalTimeout) || h.pending != nil {
		t.Fatalf("err = %v pending = %v", err, h.pending)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	h.ApprovalTimeout = time.Hour
	if _, err := h.Approve(ctx, nil); !errors.Is(err, context.Canceled) || h.pending != nil {
		t.Fatalf("err = %v", err)
	}
}

func TestSubmitAndStop(t *testing.T) {
	r := newRig(t, 100, 30)
	r.typeLine("  ")
	r.typeLine("ilk")
	r.typeLine("ikinci")
	if fmt.Sprint(r.sent) != "[ilk]" || string(r.m.input) != "ikinci" {
		t.Fatalf("sent %v, input %q", r.sent, string(r.m.input))
	}
	ctrlC := key{kind: keyCtrlC}
	if r.m.handle(ctrlC, r.now) || r.stop != 1 {
		t.Fatal("the first Ctrl-C must only stop the request")
	}
	if !r.m.handle(ctrlC, r.now) {
		t.Fatal("the second Ctrl-C must quit")
	}
	r.m.running = false
	if !r.m.handle(ctrlC, r.now) || r.stop != 1 {
		t.Fatal("Ctrl-C must quit when idle")
	}
}

// Ekran her boyutta tam oturur ve içerik terminale kaçış dizisi gönderemez.
func TestViewFitsAndIsSafe(t *testing.T) {
	r := newRig(t, 100, 30)
	bad := "\x1b[2Jkötü\x07\tsekme 漢字漢字 👍🏽 \u202eters " + strings.Repeat("uzun", 60)
	for i := range 40 {
		r.m.hub.add(entryAnswer, bad+"\n"+fmt.Sprint(i))
		r.m.hub.Terminal("alt ajan", "%10\r%50\r"+bad)
	}
	r.keys(key{keyPaste, "bir\n" + bad})
	got := r.ask(context.Background(), security.ApprovalRequest{Summary: bad, Detail: bad})
	for _, color := range []bool{false, true} {
		r.m.color = color
		for w := 1; w < 200; w += 7 {
			for h := 1; h < 60; h += 5 {
				r.m.width, r.m.height = w, h
				r.m.refresh(r.now)
				lines := r.m.view(r.now)
				if len(lines) != h {
					t.Fatalf("%dx%d: %d lines", w, h, len(lines))
				}
				for i, l := range lines {
					if n := ansi.StringWidth(l); n > w {
						t.Fatalf("%dx%d line %d is %d wide: %q", w, h, i, n, l)
					}
					if strings.ContainsAny(l, "\a\t\r\n\u202e") || strings.Contains(l, "\x1b[2J") {
						t.Fatalf("unsafe line %q", l)
					}
				}
			}
		}
	}
	if s := strings.Join(r.m.chat.lines, "\n"); strings.Contains(s, `\n`) {
		t.Fatal("a multi-line answer was joined into one line")
	}
	if s := strings.Join(r.m.term.lines, "\n"); strings.Contains(s, "%50") {
		t.Fatal("progress updates were not collapsed")
	}
	r.m.width, r.m.height = 100, 30
	r.m.refresh(r.now)
	r.now = r.now.Add(cardGuard)
	r.typeLine("d")
	result(t, got)
}

// Yukarı kaydıran kullanıcı yeni satırlarla aşağı çekilmez; sona dönünce izleme sürer.
func TestScrollStaysPut(t *testing.T) {
	r := newRig(t, 100, 20)
	add := func(n int) {
		for range n {
			r.m.hub.Terminal("", "satır")
		}
		r.m.refresh(r.now)
	}
	add(100)
	r.keys(key{kind: keyTab}, key{kind: keyPgUp})
	top := r.m.term.top
	add(50)
	if r.m.term.top != top {
		t.Fatalf("moved from %d to %d", top, r.m.term.top)
	}
	for range 20 {
		r.keys(key{kind: keyPgDn})
	}
	add(5)
	if r.m.term.top != r.m.term.max() {
		t.Fatal("not following any more")
	}
}

func TestHubEventsAndLimits(t *testing.T) {
	h := NewHub(0, 0)
	bus := events.NewBus()
	h.Subscribe(bus)
	pub := func(session string, kind types.Kind, p any) {
		if err := bus.Publish(context.Background(), types.Envelope{SessionID: session, TraceID: "ana", Kind: kind, Payload: p}); err != nil {
			t.Fatal(err)
		}
	}
	pub("ana", types.KindStateChanged, types.StateChanged{To: types.StateThinking, Step: 3})
	pub("altajan", types.KindStateChanged, types.StateChanged{To: types.StateCompleted, Step: 1})
	pub("altajan", types.KindToolCallRequested, types.ToolCallRequested{Tool: "bash_exec", Arguments: `{"command":"go  test\n./..."}`})
	if h.state != types.StateThinking || h.step != 3 || h.entries[0].text != "alt ajan altaja: bash_exec go test ./..." {
		t.Fatalf("%v %d %+v", h.state, h.step, h.entries)
	}
	h.Logger().With("a", 1).Warn("uyarı", "b", 2)
	h.Logger().Info("gösterilmez")
	if e := h.entries[len(h.entries)-1]; e.kind != entryWarn || e.text != "uyarı · a: 1 · b: 2" {
		t.Fatalf("%+v", e)
	}
	for i := range maxTermRows + 1200 {
		h.Terminal("", fmt.Sprint(i))
		h.Note("x")
	}
	if n := len(h.term); n > maxTermRows+500 || h.term[n-1] != fmt.Sprint(maxTermRows+1199) || len(h.entries) != maxEntries {
		t.Fatalf("%d rows, %d entries", n, len(h.entries))
	}
}
