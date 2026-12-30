package reference

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func anyAddr(netip.Addr) error { return nil }

func TestLoadRecognizesWhatTheUserWrote(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "sema.sql"), []byte("create table notlar;"), 0o644)
	os.WriteFile(filepath.Join(root, "ekran.png"), []byte("\x89PNG\r\n\x1a\n\x00\x00"), 0o644)
	os.WriteFile(filepath.Join(root, "ikili.bin"), []byte("a\x00b"), 0o644)
	os.WriteFile(filepath.Join(filepath.Dir(root), "disarida.txt"), []byte("gizli"), 0o644)
	os.Mkdir(filepath.Join(root, "klasor"), 0o755)
	for in, want := range map[string]Source{
		" sema.sql\n":         {Kind: KindFile, Name: "sema.sql", Text: "create table notlar;"},
		"iki satırlı\n metin": {Kind: KindText, Name: "iki satırlı metin", Text: "iki satırlı\n metin"},
	} {
		if s, err := Load(t.Context(), root, in); err != nil || s != want {
			t.Errorf("%q = %+v, %v", in, s, err)
		}
	}
	if s, _ := Load(t.Context(), root, strings.Repeat("çok ", 100)); len([]rune(s.Name)) != 61 {
		t.Errorf("name = %q", s.Name)
	}
	for in, want := range map[string]string{
		"  ": "yaz", "yok.go": "yok.go", "../disarida.txt": "outside", "klasor": "dosya değil", "ekran.png": "görseller", "ikili.bin": "metin dosyası değil",
		"file:///etc/passwd": "adres", "ftp://example.com/a": "yalnızca http", "https://ad:parola@example.com/": "parola", "http://": "geçersiz",
	} {
		if want == "outside" {
			want = "PERMISSION_DENIED"
		}
		if s, err := Load(t.Context(), root, in); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q = %+v, %v; want an error with %q", in, s, err, want)
		}
	}
}

func TestFetch(t *testing.T) {
	mux := http.NewServeMux()
	page := func(path, kind, body string) {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			if ua := r.UserAgent(); ua != "agentd" {
				t.Errorf("user agent %q", ua)
			}
			w.Header().Set("Content-Type", kind)
			w.Write([]byte(body))
		})
	}
	page("/html", "text/html; charset=utf-8", `<!doctype html><head><title>x</title></head><nav>menü <svg>y</svg> menü2</nav><header>Üst</header>
		<!-- gizli --><script>if (a<b) kod()</script><h1>Ekle&nbsp;API</h1><p>func <code>Ekle</code>(a &lt; b)</p><table><tr><td>ad</td><td>tür</td></tr></table>`)
	page("/json", "application/problem+json", `{"a":1}`)
	page("/bos", "text/html", `<script>render()</script>`)
	page("/resim", "image/png", "x")
	page("/zip", "application/zip", "x")
	page("/buyuk", "text/plain", strings.Repeat("a", maxBytes+5))
	mux.Handle("/yon", http.RedirectHandler("/json", http.StatusFound))
	mux.Handle("/dongu", http.RedirectHandler("/dongu", http.StatusFound))
	mux.Handle("/dosya", http.RedirectHandler("file:///etc/passwd", http.StatusFound))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	s, err := fetch(t.Context(), srv.URL+"/html", anyAddr)
	if want := "Üst\n\nEkle API\n\nfunc Ekle(a < b)\n\nad | tür |"; err != nil || s.Text != want || s.Kind != KindURL || s.Name != srv.URL+"/html" {
		t.Errorf("html = %q, %v", s.Text, err)
	}
	for _, p := range []string{"/json", "/yon"} {
		if s, err := fetch(t.Context(), srv.URL+p, anyAddr); err != nil || s.Text != `{"a":1}` || s.Cut {
			t.Errorf("%s = %+v, %v", p, s, err)
		}
	}
	if s, err := fetch(t.Context(), srv.URL+"/buyuk", anyAddr); err != nil || len(s.Text) != maxBytes || !s.Cut {
		t.Errorf("big page: %d bytes, cut=%v, %v", len(s.Text), s.Cut, err)
	}
	for p, want := range map[string]string{"/bos": "metin yok", "/resim": "görseller", "/zip": "application/zip", "/yok": "404", "/dongu": "yönlendirme", "/dosya": "yalnızca http"} {
		if s, err := fetch(t.Context(), srv.URL+p, anyAddr); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s = %+v, %v", p, s, err)
		}
	}
	// Bu bilgisayardaki bir hizmet, adı ne olursa olsun okunmaz.
	for _, a := range []string{srv.URL, strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)} {
		if s, err := Load(t.Context(), t.TempDir(), a+"/json"); err == nil || !strings.Contains(err.Error(), "yerel ağ") {
			t.Errorf("%s = %+v, %v", a, s, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := fetch(ctx, srv.URL+"/json", anyAddr); err == nil {
		t.Error("a cancelled fetch succeeded")
	}
}

func TestPublicOnly(t *testing.T) {
	for _, ip := range []string{"127.0.0.1", "::1", "10.0.0.5", "172.16.1.1", "192.168.1.1", "169.254.169.254", "fe80::1", "fd00::1", "0.0.0.0", "::", "100.64.0.1", "224.0.0.1", "64:ff9b::7f00:1"} {
		if publicOnly(netip.MustParseAddr(ip)) == nil {
			t.Errorf("%s was allowed", ip)
		}
	}
	for _, ip := range []string{"140.82.121.4", "2606:50c0:8000::154"} {
		if err := publicOnly(netip.MustParseAddr(ip)); err != nil {
			t.Error(err)
		}
	}
}

func TestRawGitHub(t *testing.T) {
	for in, want := range map[string]string{
		"https://github.com/golang/example":                  "https://raw.githubusercontent.com/golang/example/HEAD/README.md",
		"https://github.com/golang/example.git/":             "https://raw.githubusercontent.com/golang/example/HEAD/README.md",
		"https://github.com/golang/go/blob/master/doc/a%20b": "https://raw.githubusercontent.com/golang/go/master/doc/a%20b",
		"https://github.com/golang/go/issues/1":              "https://github.com/golang/go/issues/1",
		"https://github.com/golang":                          "https://github.com/golang",
		"https://example.com/a/b":                            "https://example.com/a/b",
	} {
		u, _ := url.Parse(in)
		if got := rawGitHub(u).String(); got != want {
			t.Errorf("%s = %s, want %s", in, got, want)
		}
	}
}
