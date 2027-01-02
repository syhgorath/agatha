package web

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/syhgorath/agatha/internal/daemon"
	"github.com/syhgorath/agatha/internal/engine"
	"github.com/syhgorath/agatha/internal/events"
	"github.com/syhgorath/agatha/internal/security"
)

type runner func(ctx context.Context, prompt string) (*engine.Result, error)

func (r runner) Run(ctx context.Context, p string) (*engine.Result, error) { return r(ctx, p) }

// StopJob, yalnızca 1 numaralı iş varmış gibi davranır.
func (r runner) StopJob(id int) bool { return id == 1 }

// cockpit, iki kez onay isteyip verilen kararları yanıt olarak dönen
// oturumlar çalıştıran bir daemon ve ona bağlı bir kokpit açar.
func cockpit(t *testing.T) *Server {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "agw") // Unix soket yolu kısa olmalı
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	build := func(_ context.Context, req daemon.Message, _ string, ap security.Approver, _ *events.Bus, terminal func(source, line string)) (daemon.Runner, string, func(), error) {
		return runner(func(ctx context.Context, _ string) (*engine.Result, error) {
			terminal("", "ilk satır")
			answer := req.Workspace + req.Model + req.Goal
			for _, cmd := range []string{"bir", "iki"} {
				resp, err := ap.Approve(ctx, []security.ApprovalRequest{{Tool: "bash_exec", Summary: cmd}})
				if err != nil {
					return nil, err
				}
				answer += " " + string(resp[0].Verdict)
			}
			return &engine.Result{Answer: answer}, nil
		}), req.Workspace, func() {}, nil
	}
	socket := filepath.Join(dir, "s")
	d, err := daemon.Listen(daemon.Config{SocketPath: socket, Build: build, Board: func(_ context.Context, m daemon.Message) (daemon.Message, error) {
		if m.Op == "bozuk" {
			return m, errors.New("geçersiz istek")
		}
		return m, nil // isteği olduğu gibi geri verir
	}, Plugins: filepath.Join(dir, "plugins"), Models: func(context.Context) ([]string, string, error) { return []string{"a", "b"}, "b", nil }})
	if err != nil {
		t.Fatal(err)
	}
	s, err := Listen("127.0.0.1:0", socket)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 2)
	go func() { done <- d.Serve(ctx) }()
	go func() { done <- s.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		for range 2 {
			select {
			case err := <-done:
				if err != nil {
					t.Error(err)
				}
			case <-time.After(5 * time.Second):
				t.Error("server did not stop")
			}
		}
	})
	return s
}

func do(t *testing.T, s *Server, method, path, body string, change func(*http.Request)) *http.Response {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	r, _ := http.NewRequestWithContext(ctx, method, "http://"+s.ln.Addr().String()+path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+s.token)
	if change != nil {
		change(r)
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// next, akıştan verilen türde bir mesaj gelene kadar okur; atladıklarını da döner.
func next(t *testing.T, sc *bufio.Scanner, typ string) (daemon.Message, []daemon.Message) {
	t.Helper()
	var skipped []daemon.Message
	for sc.Scan() {
		var m daemon.Message
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		if m.Type == typ {
			return m, skipped
		}
		skipped = append(skipped, m)
	}
	t.Fatalf("stream ended before %q: %v (%+v)", typ, sc.Err(), skipped)
	return daemon.Message{}, nil
}

func TestOnlyLoopback(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:0", ":0", "[::]:0", "192.168.1.5:0", "example.com:0"} {
		if s, err := Listen(addr, "x"); err != ErrNotLoopback {
			if s != nil {
				s.ln.Close()
			}
			t.Errorf("%s: err = %v", addr, err)
		}
	}
}

func TestEveryAPICallNeedsTheKey(t *testing.T) {
	s := cockpit(t)
	other, err := Listen("127.0.0.1:0", "x")
	if err != nil {
		t.Fatal(err)
	}
	other.ln.Close()
	if len(s.token) != 64 || s.token == other.token {
		t.Fatalf("keys: %q %q", s.token, other.token)
	}
	for _, c := range [][2]string{{"GET", "/api/sessions"}, {"POST", "/api/sessions"}, {"GET", "/api/sessions/x/events"},
		{"POST", "/api/sessions/x/approve"}, {"POST", "/api/sessions/x/cancel"}, {"POST", "/api/sessions/x/resume"}, {"POST", "/api/board"}, {"GET", "/api/yok"},
		{"GET", "/api/sessions/x/history"}, {"GET", "/api/sessions/x/diff"}, {"POST", "/api/sessions/x/archive"}, {"POST", "/api/sessions/x/unarchive"}, {"POST", "/api/archive-finished"}, {"DELETE", "/api/sessions/x"},
		{"GET", "/api/models"}, {"GET", "/api/projects"}, {"POST", "/api/folders"}, {"POST", "/api/search"},
		{"GET", "/api/plugins"}, {"POST", "/api/plugins/x/enable"}, {"POST", "/api/plugins/x/disable"}} {
		for _, h := range []string{"", "Bearer ", "Bearer " + s.token[:63], s.token + "x"} {
			r := do(t, s, c[0], c[1], `{}`, func(r *http.Request) { r.Header.Set("Authorization", h) })
			if r.StatusCode != http.StatusUnauthorized {
				t.Errorf("%v with %q = %d", c, h, r.StatusCode)
			}
		}
	}
	// Anahtar adresin sorgu bölümünde kabul edilmez: orası geçmişe ve loga düşer.
	if r := do(t, s, "GET", "/api/sessions?key="+s.token, "", func(r *http.Request) { r.Header.Del("Authorization") }); r.StatusCode != http.StatusUnauthorized {
		t.Errorf("query key = %d", r.StatusCode)
	}
}

// DNS rebinding: saldırgan sitenin alan adı 127.0.0.1'e çözülse de Host
// başlığı onun adını taşır.
func TestUnknownHostIsRefused(t *testing.T) {
	s := cockpit(t)
	for _, path := range []string{"/", "/api/sessions"} {
		if r := do(t, s, "GET", path, "", func(r *http.Request) { r.Host = "evil.example:8080" }); r.StatusCode != http.StatusForbidden {
			t.Errorf("%s = %d", path, r.StatusCode)
		}
	}
}

// Sayfa model ve dosya içeriği gösterir: hiçbir metin HTML olarak
// yorumlanmamalı, satır içi betik çalışmamalı, dışarıya istek gitmemeli.
func TestPageIsLockedDown(t *testing.T) {
	s := cockpit(t)
	r := do(t, s, "GET", "/", "", func(r *http.Request) { r.Header.Del("Authorization") })
	page, _ := io.ReadAll(r.Body)
	if r.StatusCode != 200 || !strings.Contains(string(page), "Agatha") || strings.Contains(string(page), s.token) {
		t.Fatalf("page = %d\n%s", r.StatusCode, page)
	}
	csp := r.Header.Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'none'", "script-src 'self'", "connect-src 'self'", "frame-ancestors 'none'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP lacks %q: %s", want, csp)
		}
	}
	if strings.Contains(csp, "unsafe") || r.Header.Get("X-Content-Type-Options") != "nosniff" || r.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Errorf("headers = %v", r.Header)
	}
	fs.WalkDir(static, "static", func(p string, d fs.DirEntry, _ error) error {
		if d.IsDir() {
			return nil
		}
		b, _ := static.ReadFile(p)
		for _, bad := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval(", "https://", "http://", "<script>", "<style"} {
			if strings.Contains(string(b), bad) {
				t.Errorf("%s contains %s", p, bad)
			}
		}
		return nil
	})
}

// Regresyon: formun içindeki kayıtlı plan satırının türü yazılmadığı için
// tıklanınca dolu formu da gönderiyor, istenmeyen bir görev başlatıyordu.
// Betikler aynı alanı paylaşır: iki dosyada aynı ad tanımlanırsa tarayıcı
// ikinci dosyayı hiç çalıştırmaz.
func TestScriptsDoNotShareNames(t *testing.T) {
	files, _ := fs.Glob(static, "static/*.js")
	if len(files) < 2 {
		t.Fatalf("scripts = %v", files)
	}
	names := regexp.MustCompile(`(?m)^(?:let|const|(?:async )?function) (\w+)`)
	seen := map[string]string{}
	for _, f := range files {
		b, err := fs.ReadFile(static, f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range names.FindAllStringSubmatch(string(b), -1) {
			if other, ok := seen[m[1]]; ok {
				t.Errorf("%s is declared in both %s and %s", m[1], other, f)
			}
			seen[m[1]] = f
		}
	}
}

func TestButtonsDoNotSubmitTheForm(t *testing.T) {
	page, _ := static.ReadFile("static/index.html")
	_, form, _ := strings.Cut(string(page), "<form")
	form, _, _ = strings.Cut(form, "</form>")
	submits := 0
	for _, b := range strings.Split(form, "<button")[1:] {
		tag, _, _ := strings.Cut(b, ">")
		if !strings.Contains(tag, `type="button"`) {
			submits++
		}
	}
	js, _ := static.ReadFile("static/app.js")
	if submits != 1 || !strings.Contains(string(js), `if (tag === "button") e.type = "button"`) {
		t.Errorf("%d submit buttons; el() must create plain buttons", submits)
	}
}

func TestApproveFromTheBrowser(t *testing.T) {
	s := cockpit(t)
	r := do(t, s, "POST", "/api/sessions", `{"prompt":"görev","workspace":"/ws"}`, nil)
	sc := bufio.NewScanner(r.Body)
	started, _ := next(t, sc, daemon.TypeStarted)
	if started.Prompt != "" && started.Prompt != "görev" {
		t.Fatalf("started = %+v", started)
	}
	base := "/api/sessions/" + started.SessionID
	first, _ := next(t, sc, daemon.TypeApprovalRequest)

	send := func(id, verdict string) int {
		return do(t, s, "POST", base+"/approve", `{"approval_id":"`+id+`","responses":[{"verdict":"`+verdict+`"}]}`, nil).StatusCode
	}
	if c := send("", "approve"); c != http.StatusBadRequest {
		t.Errorf("approval without an id = %d", c)
	}
	if c := send(first.ApprovalID, "approve"); c != http.StatusOK {
		t.Fatalf("approve = %d", c)
	}
	second, _ := next(t, sc, daemon.TypeApprovalRequest)
	// Bayat sekme ilk kartı yeniden onaylarsa ikinci istek onaylanmamalı.
	if c := send(first.ApprovalID, "approve"); c != http.StatusBadRequest {
		t.Errorf("stale approval = %d", c)
	}
	if c := send(second.ApprovalID, "deny"); c != http.StatusOK {
		t.Fatalf("deny = %d", c)
	}
	res, _ := next(t, sc, daemon.TypeResult)
	if res.Answer != "/ws approve deny" {
		t.Fatalf("result = %+v", res)
	}

	// Biten oturum yeniden açılınca istek, çıktı ve sonuç geri gelir.
	sc = bufio.NewScanner(do(t, s, "GET", base+"/events", "", nil).Body)
	started, _ = next(t, sc, daemon.TypeStarted)
	out, _ := next(t, sc, daemon.TypeTerminal)
	res, _ = next(t, sc, daemon.TypeResult)
	if started.Prompt != "görev" || out.Line != "ilk satır" || res.Answer != "/ws approve deny" {
		t.Fatalf("replay = %+v %+v %+v", started, out, res)
	}
}

// Sekme kapanınca oturum sürer; aynı klasörde ikinci oturum açılamaz; iptal
// edilen oturumun akışı biter.
func TestClosedTabBusyAndCancel(t *testing.T) {
	s := cockpit(t)
	home, _ := os.UserHomeDir()
	r := do(t, s, "POST", "/api/sessions", `{"prompt":"p","workspace":"~/ws"}`, nil)
	sc := bufio.NewScanner(r.Body)
	m, _ := next(t, sc, daemon.TypeApprovalRequest)
	r.Body.Close()

	if r := do(t, s, "POST", "/api/sessions", `{"prompt":"p","workspace":"`+filepath.Join(home, "ws")+`"}`, nil); r.StatusCode != http.StatusConflict {
		t.Errorf("busy = %d", r.StatusCode)
	}
	sc = bufio.NewScanner(do(t, s, "GET", "/api/sessions/"+m.SessionID+"/events", "", nil).Body)
	next(t, sc, daemon.TypeApprovalRequest)

	var list daemon.Message
	json.NewDecoder(do(t, s, "GET", "/api/sessions", "", nil).Body).Decode(&list)
	if len(list.Sessions) != 1 || !list.Sessions[0].Waiting {
		t.Errorf("list = %+v", list)
	}
	if r := do(t, s, "POST", "/api/sessions/"+m.SessionID+"/cancel", "", nil); r.StatusCode != http.StatusOK {
		t.Fatalf("cancel = %d", r.StatusCode)
	}
	if m, _ := next(t, sc, daemon.TypeError); m.Code != daemon.ErrCodeFailed {
		t.Fatalf("final = %+v", m)
	}
}

func TestErrorsReachThePage(t *testing.T) {
	s := cockpit(t)
	for _, c := range []struct {
		method, path, body string
		want               int
	}{
		{"POST", "/api/sessions", `{"prompt":""}`, http.StatusBadRequest},
		{"POST", "/api/sessions", `bozuk`, http.StatusBadRequest},
		{"POST", "/api/sessions", `{"prompt":"` + strings.Repeat("a", maxBody) + `"}`, http.StatusBadRequest},
		{"GET", "/api/sessions/yok/events", "", http.StatusNotFound},
		{"POST", "/api/sessions/yok/cancel", "", http.StatusNotFound},
	} {
		r := do(t, s, c.method, c.path, c.body, nil)
		var m daemon.Message
		if err := json.NewDecoder(r.Body).Decode(&m); r.StatusCode != c.want || err != nil || m.Error == "" {
			t.Errorf("%s %s = %d %+v %v", c.method, c.path, r.StatusCode, m, err)
		}
	}
	s.socket += "yok"
	if r := do(t, s, "GET", "/api/sessions", "", nil); r.StatusCode != http.StatusBadGateway {
		t.Errorf("daemon down = %d", r.StatusCode)
	}
}

// Form seçenekleri daemon'dan gelir ve seçilen model oturuma ulaşır.
func TestFormReachesTheDaemon(t *testing.T) {
	s := cockpit(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	os.MkdirAll(filepath.Join(home, "iş", "api"), 0o755)
	get := func(method, path, body string) (m daemon.Message) {
		t.Helper()
		r := do(t, s, method, path, body, nil)
		if err := json.NewDecoder(r.Body).Decode(&m); r.StatusCode != http.StatusOK || err != nil {
			t.Fatalf("%s = %d %v %+v", path, r.StatusCode, err, m)
		}
		return m
	}
	if m := get("GET", "/api/models", ""); strings.Join(m.Models, " ") != "a b" || m.Model != "b" {
		t.Errorf("models = %+v", m)
	}
	if m := get("GET", "/api/projects", ""); m.Type != daemon.TypeProjects {
		t.Errorf("projects = %+v", m)
	}
	for path, want := range map[string]string{"": "iş", "~": "iş", "~/iş": "api"} {
		if m := get("POST", "/api/folders", `{"path":"`+path+`"}`); strings.Join(m.Folders, " ") != want {
			t.Errorf("folders %q = %+v", path, m)
		}
	}
	if r := do(t, s, "POST", "/api/folders", `{"path":"~iş"}`, nil); r.StatusCode != http.StatusBadRequest { // başka kullanıcının evi
		t.Errorf("~iş = %d", r.StatusCode)
	}

	sc := bufio.NewScanner(do(t, s, "POST", "/api/sessions", `{"prompt":"p","workspace":"/ws","model":"a","goal":"+h"}`, nil).Body)
	for range 2 {
		q, _ := next(t, sc, daemon.TypeApprovalRequest)
		for query, want := range map[string]int{"ws": 1, "olmayan": 0} {
			if m := get("POST", "/api/search", `{"query":"`+query+`"}`); len(m.Sessions) != want {
				t.Errorf("search %q = %+v", query, m.Sessions)
			}
		}
		if m := get("POST", "/api/search", `{"query":"ws","archived":true}`); len(m.Sessions) != 0 {
			t.Errorf("archive search = %+v", m.Sessions)
		}
		do(t, s, "POST", "/api/sessions/"+q.SessionID+"/approve", `{"approval_id":"`+q.ApprovalID+`","responses":[{"verdict":"deny"}]}`, nil)
	}
	if res, _ := next(t, sc, daemon.TypeResult); res.Answer != "/wsa+h deny deny" {
		t.Errorf("result = %+v", res)
	}
}

// Eklenti yalnızca kullanıcının gördüğü haliyle açılır.
func TestPluginsFromTheBrowser(t *testing.T) {
	s := cockpit(t)
	ask := func(method, path, body string) (m daemon.Message, code int) {
		t.Helper()
		r := do(t, s, method, path, body, nil)
		if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
			t.Fatal(err)
		}
		return m, r.StatusCode
	}
	m, code := ask("GET", "/api/plugins", "")
	if code != http.StatusOK || len(m.Plugins) != 0 || filepath.Base(m.Workspace) != "plugins" {
		t.Fatalf("empty = %d %+v", code, m)
	}
	dir := filepath.Join(m.Workspace, "p")
	write := func(command string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(`{"name":"p","env":["YOK_BOYLE"],"tools":[{"name":"t","description":"a\u202eb","command":["`+command+`"]}]}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("true")
	m, _ = ask("GET", "/api/plugins", "")
	p := m.Plugins[0]
	if p.Known || p.Enabled || p.Digest == "" || p.Tools[0].Description != "ab" || p.Tools[0].Command != "true" || strings.Join(p.NotGranted, "") != "YOK_BOYLE" {
		t.Fatalf("new = %+v", p)
	}
	write("false")
	for _, body := range []string{`{"digest":"` + p.Digest + `"}`, `{}`} {
		if m, code := ask("POST", "/api/plugins/p/enable", body); code != http.StatusBadRequest || !strings.Contains(m.Error, "değişti") {
			t.Errorf("stale enable = %d %+v", code, m)
		}
	}
	m, _ = ask("GET", "/api/plugins", "")
	if m.Plugins[0].Enabled {
		t.Fatal("a plugin the user did not see was enabled")
	}
	m, code = ask("POST", "/api/plugins/p/enable", `{"digest":"`+m.Plugins[0].Digest+`"}`)
	if p := m.Plugins[0]; code != http.StatusOK || !p.Enabled || p.NotGranted != nil || strings.Join(p.Unset, "") != "YOK_BOYLE" {
		t.Errorf("enabled = %d %+v", code, p)
	}
	if m, code = ask("POST", "/api/plugins/p/disable", ""); code != http.StatusOK || m.Plugins[0].Enabled || !m.Plugins[0].Known {
		t.Errorf("disabled = %d %+v", code, m)
	}
	if m, code = ask("POST", "/api/plugins/..%2Fx/enable", `{}`); code != http.StatusBadRequest {
		t.Errorf("unknown = %d %+v", code, m)
	}
}

// Plan ve konsey istekleri daemon'a eksiksiz ulaşır.
func TestBoardReachesTheDaemon(t *testing.T) {
	s := cockpit(t)
	home, _ := os.UserHomeDir()
	r := do(t, s, "POST", "/api/board", `{"workspace":"~/ws","op":"plan_edit","record_id":"p1","args":["t1","yeni"],"deep":true}`, nil)
	var m daemon.Message
	json.NewDecoder(r.Body).Decode(&m)
	if r.StatusCode != http.StatusOK || m.Type != daemon.TypeBoard || m.Workspace != filepath.Join(home, "ws") || m.Op != "plan_edit" ||
		m.RecordID != "p1" || strings.Join(m.Args, " ") != "t1 yeni" || !m.Deep {
		t.Errorf("board = %d %+v", r.StatusCode, m)
	}
	if r := do(t, s, "POST", "/api/board", `{"workspace":"/ws","op":"bozuk"}`, nil); r.StatusCode != http.StatusBadRequest {
		t.Errorf("refused board = %d", r.StatusCode)
	}

	sc := bufio.NewScanner(do(t, s, "POST", "/api/sessions", `{"workspace":"/ws","op":"plan_run","record_id":"p1","args":["t1"]}`, nil).Body)
	next(t, sc, daemon.TypeStarted)
	if m, _ := next(t, sc, daemon.TypeStarted); m.Op != daemon.OpPlanRun || m.RecordID != "p1" || strings.Join(m.Args, "") != "t1" {
		t.Errorf("started = %+v", m)
	}
}

func TestStopJobFromTheBrowser(t *testing.T) {
	s := cockpit(t)
	r := do(t, s, "POST", "/api/sessions", `{"prompt":"görev","workspace":"/ws"}`, nil)
	m, _ := next(t, bufio.NewScanner(r.Body), daemon.TypeStarted)
	for path, want := range map[string]int{
		m.SessionID + "/jobs/1/stop": http.StatusOK,
		m.SessionID + "/jobs/2/stop": http.StatusNotFound,
		m.SessionID + "/jobs/x/stop": http.StatusNotFound,
		"yok/jobs/1/stop":            http.StatusNotFound,
	} {
		if r := do(t, s, "POST", "/api/sessions/"+path, "", nil); r.StatusCode != want {
			t.Errorf("%s = %d, want %d", path, r.StatusCode, want)
		}
	}
}
