package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/syhgorath/agatha/internal/llm"
)

// councilServer, rolleri sistem talimatından tanıyan sahte modeldir.
type councilServer struct {
	mu    sync.Mutex
	reply map[string][]string // rol → sıradaki cevaplar (sonuncusu tekrarlanır)
	seen  map[string][]string // rol → aldığı görev metinleri
	tools map[string]bool
	msgs  [][]llm.Message
}

func (c *councilServer) start(t *testing.T) string {
	c.seen, c.tools = map[string][]string{}, map[string]bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Messages []llm.Message
			Tools    []llm.ToolDef
		}
		json.NewDecoder(r.Body).Decode(&req)
		role := ""
		for _, name := range []string{"researcher in the council", "reviewer in the council", "planning agent"} {
			if strings.Contains(req.Messages[0].Content, name) {
				role = strings.Fields(name)[0]
			}
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		c.msgs = append(c.msgs, req.Messages)
		if len(req.Messages) == 2 {
			c.seen[role] = append(c.seen[role], req.Messages[1].Content)
		}
		for _, d := range req.Tools {
			c.tools[d.Function.Name] = true
		}
		q := c.reply[role]
		if len(q) > 1 {
			c.reply[role] = q[1:]
		}
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": llm.Message{Role: llm.RoleAssistant, Content: q[0]}}}})
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

const goodReview = `{"points":["k1 iyi"],"risks":[{"risk":"Disk dolar","mitigation":"sınır koy"},{"risk":"Kilitlenme olur","mitigation":"WAL aç"}]}`

func TestCouncilFromTopicToPlan(t *testing.T) {
	ws, dir := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(ws, "main.go"), []byte("package main\n"), 0o644)
	os.WriteFile(filepath.Join(ws, "ayar.json"), []byte(`{"gizli-ayar": 1}`), 0o644)
	os.WriteFile(filepath.Join(ws, "buyuk.go"), []byte("package main\n"+strings.Repeat("// "+strings.Repeat("uzun ", 20)+"\n", 150)), 0o644)
	srv := &councilServer{reply: map[string][]string{
		"researcher": {
			`{"points":["main.go var"],"decisions":[{"id":"k1","topic":"Depo","decision":"SQLite kullan","reason":"tek dosya"},{"id":"k2","topic":"Dil","decision":"Go kullan","reason":"proje Go"}],"questions":["Kaç kullanıcı olacak?"]}`,
			`{"points":["Uygun"],"decisions":[{"id":"k2","topic":"Dil","decision":"Go 1.26 kullan","reason":"sürüm"}]}`,
		},
		// İlk cevapta tek risk var: geri çevrilir.
		"reviewer": {`{"points":[],"risks":[{"risk":"Disk dolar","mitigation":"x"}]}`, goodReview},
		"planning": {`{"goal":"notları sakla","tasks":[{"id":"t1","module":"a","title":"depo","description":"k1 kararına göre yaz","depends_on":[],"changes_code":true},{"id":"t2","module":"a","title":"arayüz","description":"komut ekle","depends_on":["t1"],"changes_code":true}]}`},
	}}
	url := srv.start(t)
	do := func(want int, args ...string) (string, string) {
		t.Helper()
		e, out, errOut := env("", false)
		base := []string{args[0], "--ollama-url", url, "--workspace", ws, "--db", filepath.Join(dir, "a.db"), "--audit-log", "", "--log-dir", dir}
		if code := run(context.Background(), append(base, args[1:]...), e); code != want {
			t.Fatalf("%v: exit %d, want %d\n%s\n%s", args, code, want, out, errOut)
		}
		return out.String(), errOut.String()
	}
	has := func(text string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(text, w) {
				t.Fatalf("%q missing in:\n%s", w, text)
			}
		}
	}

	out, _ := do(0, "council", "new", "notları", "sakla; anahtar sk-ant-api03-"+strings.Repeat("A", 90))
	has(out, "Tur 1/6", "main.go var", "Kaç kullanıcı", "Disk dolar → sınır koy", "[ÖNERİ] k1 Depo: SQLite kullan", "[ÖNERİ] k2")
	if strings.Contains(out, "AAAAAA") {
		t.Fatal("the secret in the topic was stored")
	}
	has(srv.seen["researcher"][0], "Topic: notları sakla", "main.go")
	has(srv.seen["reviewer"][0], "SQLite kullan")
	// İki rol de küçük kaynak dosyaları görür; ayar dosyaları ve sığmayanlar yalnızca listededir.
	for _, role := range []string{"researcher", "reviewer"} {
		text := srv.seen[role][0]
		has(text, "package main", "ayar.json", "buyuk.go")
		if strings.Contains(text, "gizli-ayar") || strings.Contains(text, "uzun uzun") {
			t.Fatalf("%s got a file it should not:\n%s", role, text)
		}
	}
	if len(srv.seen["reviewer"]) != 1 || len(srv.tools) != 2 || !srv.tools["read_file"] || !srv.tools["list_dir"] {
		t.Fatalf("tools = %v", srv.tools)
	}

	// Eksikler varken kilitlenmez; belirsiz onay soruya döner.
	_, errOut := do(1, "council", "say", "planı kilitle")
	has(errOut, "onaylanmış karar yok", "k1, k2")
	_, errOut = do(1, "council", "say", "tamam")
	has(errOut, "hangi kararı", "k1, k2")
	calls := len(srv.msgs)
	out, _ = do(0, "council", "say", "k1 onaylıyorum")
	has(out, "[KARAR] k1", "[ÖNERİ] k2")
	if len(srv.msgs) != calls {
		t.Fatal("an approval was sent to the model")
	}

	// İkinci tur: araştırmacı defteri ve mesajı görür, k2'yi değiştirir.
	out, _ = do(0, "council", "say", "Go sürümü ne olsun?")
	has(srv.seen["researcher"][1], "k1 [DECIDED] Depo: SQLite kullan", "The user now says: Go sürümü ne olsun?", "risk: Disk dolar")
	has(out, "Tur 2/6", "Sen:", "[KARAR] k1", "[ÖNERİ] k2 Dil: Go 1.26 kullan", "önceki öneri: Go kullan")
	do(0, "council", "say", "tamam") // tek açık karar: k2

	out, errOut = do(0, "council", "say", "Planı kilitle")
	has(out, "[DRAFT] t1", "k1 = Depo: SQLite kullan", "k2 = Dil: Go 1.26 kullan")
	has(errOut, "Hiçbir görev çalıştırılmadı")
	has(srv.seen["planning"][0], "k1 Depo: SQLite kullan", "k2 Dil: Go 1.26 kullan")
	if out, _ = do(0, "plan", "show"); strings.Count(out, "k1 = ") != 1 || strings.Count(out, "k2 = ") != 2 {
		t.Fatalf("decisions are not in the right tasks:\n%s", out)
	}
	_, errOut = do(1, "council", "say", "bir şey daha")
	has(errOut, "kilitlendi")
	out, _ = do(0, "council", "list")
	has(out, "kilitli, plan ")
	out, _ = do(0, "council", "show")
	has(out, "Tur 1/6", "Tur 2/6", "Kilitli: plan")
}

// Kontrolcü iki risk yazamazsa tur kaydedilmez; plan yazılamazsa konsey açık kalır.
func TestCouncilFailedStepsChangeNothing(t *testing.T) {
	srv := &councilServer{reply: map[string][]string{
		"researcher": {`{"decisions":[{"id":"k1","topic":"Depo","decision":"SQLite","reason":"r"}]}`},
		"reviewer":   {`{"risks":[]}`},
		"planning":   {"yazamadım"},
	}}
	url, ws, db := srv.start(t), t.TempDir(), filepath.Join(t.TempDir(), "a.db")
	do := func(args ...string) (int, string) {
		e, out, errOut := env("", false)
		code := run(context.Background(), append([]string{"council", "--ollama-url", url, "--workspace", ws, "--db", db, "--audit-log", ""}, args...), e)
		return code, out.String() + errOut.String()
	}
	if code, out := do("new", "x"); code != 1 || !strings.Contains(out, "kontrolcü turu tamamlayamadı") {
		t.Fatalf("code=%d\n%s", code, out)
	}
	if _, out := do("list"); !strings.Contains(out, "konsey yok") {
		t.Fatal(out)
	}
	srv.reply["reviewer"] = []string{goodReview}
	do("new", "x")
	do("decide", "k1")
	if code, out := do("lock"); code != 1 || !strings.Contains(out, "konsey açık kaldı") {
		t.Fatalf("code=%d\n%s", code, out)
	}
	if code, out := do("reject", "k1", "vazgeçtim"); code != 0 || !strings.Contains(out, "[RET] k1") || strings.Contains(out, "Kilitli") {
		t.Fatalf("code=%d\n%s", code, out)
	}
	for _, args := range [][]string{{"decide"}, {"amend", "k1"}, {"olmayan"}} {
		if code, _ := do(args...); code != 2 {
			t.Errorf("%v: code %d", args, code)
		}
	}
}
