package fs

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/syhgorath/agatha/internal/memory"
)

var numbered = regexp.MustCompile(`(?m)^ *(\d+) \| `)

// readRange, dosyayı okur ve gösterilen ilk ve son satırı döner. Çıktı motorun
// kırpma eşiğine hiç takılmamalıdır: kırpılan okumanın ortası modele gitmez.
func readRange(t *testing.T, root, args string) (out string, from, to int) {
	t.Helper()
	out, err := (&ReadFileTool{Root: root}).Execute(context.Background(), args)
	if err != nil {
		t.Fatal(err)
	}
	if r, err := memory.NewTruncator("", "").Process("c", out); err != nil || r.Truncated {
		t.Errorf("%s: %d bytes would be cut by the engine (%v)", args, len(out), err)
	}
	shown := numbered.FindAllStringSubmatch(out, -1)
	for i, m := range shown {
		n, _ := strconv.Atoi(m[1])
		if i == 0 {
			from = n
		} else if n != to+1 {
			t.Fatalf("%s: line %d follows %d", args, n, to)
		}
		to = n
	}
	return out, from, to
}

func numberedLines(n int, text string) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "\t%s%d\n", text, i+1)
	}
	return b.String()
}

// Ölçümde model 134 satırlık dosyanın ilk 10 satırını iki kez okudu ve 68.
// satırdaki hatalı işlevi hiç göremeden adım sınırına takıldı.
func TestNarrowReadsAreWidened(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "kisa.go"), numberedLines(134, "kisa"))
	write(t, filepath.Join(root, "uzun.go"), numberedLines(1000, "x"))
	for _, c := range []struct {
		args     string
		from, to int
		note     string
	}{
		{`{"path":"kisa.go","start_line":1,"end_line":10}`, 1, 134, "(toplam 134 satır)\n"},
		{`{"path":"kisa.go","start_line":68,"end_line":20}`, 1, 134, "(toplam 134 satır)\n"},
		{`{"path":"kisa.go","start_line":500}`, 1, 134, "(toplam 134 satır)\n"},
		{`{"path":"uzun.go"}`, 1, 190, "devamı için start_line=191 kullanın"},
		{`{"path":"uzun.go","start_line":191}`, 191, 380, "191-380 gösterildi, devamı için start_line=381 kullanın"},
		{`{"path":"uzun.go","start_line":1,"end_line":10}`, 1, 100, "1-100 gösterildi, devamı"},
		{`{"path":"uzun.go","start_line":500,"end_line":509}`, 455, 554, "455-554 gösterildi, devamı"},
		{`{"path":"uzun.go","start_line":500,"end_line":20}`, 500, 689, "devamı"},
		{`{"path":"uzun.go","start_line":300,"end_line":420}`, 300, 420, "devamı"},
		{`{"path":"uzun.go","start_line":300,"end_line":900}`, 300, 489, "start_line=490"},
		{`{"path":"uzun.go","start_line":995,"end_line":1000}`, 948, 1000, "948-1000 gösterildi)\n"},
		{`{"path":"uzun.go","start_line":2000}`, 0, 0, "(toplam 1000 satır)\n"},
	} {
		out, from, to := readRange(t, root, c.args)
		if from != c.from || to != c.to || !strings.HasSuffix(strings.TrimSpace(out), strings.TrimSpace(c.note)) && !strings.Contains(out, c.note) {
			t.Errorf("%s: %d-%d, want %d-%d %q\n%s", c.args, from, to, c.from, c.to, c.note, out[max(len(out)-120, 0):])
		}
	}
}

// Uzun satırlarda sayfayı bayt sınırı belirler; istenen satırlar büyütmenin
// gerisinde kalmaz ve sayfalar izlenince dosyanın bütün satırları görülür.
func TestReadPagesFitTheEngineLimit(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "genis.go"), numberedLines(150, strings.Repeat("y", 150)))
	write(t, filepath.Join(root, "dev.txt"), strings.Repeat(strings.Repeat("z", 5000)+"\n", 20))

	_, from, to := readRange(t, root, `{"path":"genis.go","start_line":80,"end_line":110}`)
	if from > 80 || to < 110 {
		t.Errorf("asked for 80-110, got %d-%d", from, to)
	}
	for _, f := range []string{"genis.go", "dev.txt"} {
		next, pages := 1, 0
		for next > 0 {
			out, from, to := readRange(t, root, fmt.Sprintf(`{"path":%q,"start_line":%d}`, f, next))
			if from != next || to < from || pages > 20 {
				t.Fatalf("%s: page from %d shows %d-%d", f, next, from, to)
			}
			pages++
			if next = 0; strings.Contains(out, "devamı için") {
				next = to + 1
			} else if want := map[string]int{"genis.go": 150, "dev.txt": 20}[f]; to != want {
				t.Errorf("%s: pages end at %d, want %d", f, to, want)
			}
		}
	}
}
