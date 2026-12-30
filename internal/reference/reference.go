// Package reference, kullanıcının bir plan görevine eklediği kaynağı (web
// adresi, proje dosyası ya da yapıştırılmış metin) düz metin olarak getirir.
// Adresleri yalnızca kullanıcı verir; modelin buraya ulaşan bir aracı yoktur.
package reference

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/syhgorath/agatha/internal/tools/fs"
)

// Kaynak türleri.
const (
	KindURL  = "url"
	KindFile = "file"
	KindText = "text"
)

const (
	maxBytes     = 2 << 20 // indirilen ya da okunan en fazla bayt
	maxRedirects = 5
	fetchTimeout = 30 * time.Second
)

// Source, getirilmiş bir kaynaktır.
type Source struct {
	Kind string
	Name string // adres, dosya yolu ya da metnin başı
	Text string
	Cut  bool // yalnızca ilk maxBytes okundu
}

var errImage = errors.New("görseller özetlenemiyor: kullanılan model yalnızca metin okuyor; görselde önemli olanı yazıyla ekle")

// Load, kullanıcının yazdığını tanır: http(s) adresi, boşluk içermiyorsa proje
// dosyası, değilse metnin kendisi.
func Load(ctx context.Context, root, input string) (Source, error) {
	input = strings.TrimSpace(input)
	switch {
	case input == "":
		return Source{}, errors.New("eklenecek bir adres, dosya ya da metin yaz")
	case strings.ContainsAny(input, " \t\n"):
		name := []rune(strings.Join(strings.Fields(input), " "))
		if len(name) > 60 {
			name = append(name[:60:60], '…')
		}
		return Source{Kind: KindText, Name: string(name), Text: input}, nil
	case strings.Contains(input, "://"):
		return fetch(ctx, input, publicOnly)
	}
	return readFile(root, input)
}

func readFile(root, name string) (s Source, err error) {
	path, err := fs.ResolveInRoot(root, name)
	if err != nil {
		return s, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return s, fmt.Errorf("projede %s dosyası yok", name)
	}
	if !info.Mode().IsRegular() {
		return s, fmt.Errorf("%s bir dosya değil", name)
	}
	f, err := os.Open(path)
	if err != nil {
		return s, err
	}
	defer f.Close()
	body, cut, err := readAll(f)
	if err != nil {
		return s, err
	}
	if strings.HasPrefix(http.DetectContentType(body), "image/") {
		return s, errImage
	}
	if bytes.IndexByte(body, 0) >= 0 {
		return s, fmt.Errorf("%s bir metin dosyası değil", name)
	}
	return Source{Kind: KindFile, Name: name, Text: strings.ToValidUTF8(string(body), "�"), Cut: cut}, nil
}

func readAll(r io.Reader) (body []byte, cut bool, err error) {
	body, err = io.ReadAll(io.LimitReader(r, maxBytes+1))
	if len(body) > maxBytes {
		return body[:maxBytes], true, err
	}
	return body, false, err
}

// fetch, sayfayı indirir. allow, bağlanılacak her IP adresine (yönlendirmeler
// dahil, ad çözümlendikten sonra) sorulur.
func fetch(ctx context.Context, address string, allow func(netip.Addr) error) (s Source, err error) {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" {
		return s, fmt.Errorf("geçersiz adres: %s", address)
	}
	if err := checkURL(u); err != nil {
		return s, err
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second, Control: func(_, addr string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(addr)
		if err != nil {
			return err
		}
		return allow(ap.Addr().Unmap())
	}}
	client := &http.Client{
		Timeout: fetchTimeout,
		// Proxy yok: vekil sunucu, bağlanılan adresin denetimini atlatırdı.
		Transport: &http.Transport{DialContext: dialer.DialContext, TLSHandshakeTimeout: 10 * time.Second, DisableKeepAlives: true},
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) > maxRedirects {
				return errors.New("çok fazla yönlendirme")
			}
			return checkURL(r.URL)
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawGitHub(u).String(), nil)
	if err != nil {
		return s, err
	}
	req.Header.Set("User-Agent", "agentd")
	req.Header.Set("Accept", "text/html, text/*, application/json;q=0.9, */*;q=0.1")
	res, err := client.Do(req)
	if err != nil {
		return s, fmt.Errorf("sayfa indirilemedi: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return s, fmt.Errorf("sayfa indirilemedi: %s %s", address, res.Status)
	}
	body, cut, err := readAll(res.Body)
	if err != nil {
		return s, fmt.Errorf("sayfa indirilemedi: %w", err)
	}
	kind, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if kind == "" {
		kind, _, _ = mime.ParseMediaType(http.DetectContentType(body))
	}
	text := strings.ToValidUTF8(string(body), "�")
	switch {
	case strings.HasPrefix(kind, "image/"):
		return s, errImage
	case kind == "text/html" || kind == "application/xhtml+xml":
		text = plain(text)
	case !textual.MatchString(kind) || bytes.IndexByte(body, 0) >= 0:
		return s, fmt.Errorf("bu türde bir içerik okunamıyor: %s", kind)
	}
	if strings.TrimSpace(text) == "" {
		return s, errors.New("sayfada okunacak metin yok; içeriği tarayıcıda oluşan bir sayfa olabilir, önemli kısmını yapıştır")
	}
	return Source{Kind: KindURL, Name: address, Text: text, Cut: cut}, nil
}

var textual = regexp.MustCompile(`^text/|[/+](json|xml|yaml|x-yaml|toml|javascript|x-sh|graphql)$`)

func checkURL(u *url.URL) error {
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("yalnızca http ve https adresleri okunur: %s", u.Scheme)
	}
	if u.User != nil {
		return errors.New("içinde kullanıcı adı ya da parola olan adres kullanılamaz")
	}
	return nil
}

var (
	cgnat = netip.MustParsePrefix("100.64.0.0/10")
	nat64 = netip.MustParsePrefix("64:ff9b::/96")
)

// publicOnly, bir sayfanın yönlendirmeyle bu bilgisayardaki ya da yerel ağdaki
// bir hizmeti (bulut kimlik adresi 169.254.169.254 gibi) okutmasını engeller.
func publicOnly(ip netip.Addr) error {
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || cgnat.Contains(ip) || nat64.Contains(ip) {
		return fmt.Errorf("yerel ağdaki adresler okunmaz: %s", ip)
	}
	return nil
}

// rawGitHub, GitHub'daki dosya sayfasını dosyanın kendisine, depo sayfasını
// README'sine çevirir.
func rawGitHub(u *url.URL) *url.URL {
	if u.Host != "github.com" && u.Host != "www.github.com" {
		return u
	}
	raw := func(path string) *url.URL {
		out, err := url.Parse("https://raw.githubusercontent.com/" + path)
		if err != nil {
			return u
		}
		return out
	}
	switch p := strings.Split(strings.Trim(u.EscapedPath(), "/"), "/"); {
	case len(p) == 2:
		return raw(p[0] + "/" + strings.TrimSuffix(p[1], ".git") + "/HEAD/README.md")
	case len(p) > 4 && p[2] == "blob":
		return raw(p[0] + "/" + p[1] + "/" + strings.Join(p[3:], "/"))
	}
	return u
}

var (
	hidden = func() (out []*regexp.Regexp) {
		out = append(out, regexp.MustCompile(`(?s)<!--.*?-->`))
		for _, tag := range []string{"script", "style", "noscript", "svg", "template", "head", "nav", "footer"} {
			out = append(out, regexp.MustCompile(`(?is)<`+tag+`\b[^>]*>.*?</`+tag+`\s*>`))
		}
		return out
	}()
	breaks = regexp.MustCompile(`(?i)</?(?:p|div|br|li|ul|ol|tr|table|h[1-6]|pre|section|article|header|main|blockquote|dt|dd|hr)\b[^>]*>`)
	cells  = regexp.MustCompile(`(?i)</t[dh]\s*>`)
	tags   = regexp.MustCompile(`</?[a-zA-Z][^>]*>|<![^>]*>`)
	spaces = regexp.MustCompile(`[ \t\r\f\x{00a0}]+`)
	blank  = regexp.MustCompile(`\n[ \n]*\n`)
)

// plain, HTML'in okunan metnini çıkarır. Çıktı yalnızca modele veri olarak
// gider, hiçbir yerde HTML diye yorumlanmaz; bu yüzden tam bir ayrıştırıcı
// gerekmez.
func plain(s string) string {
	for _, h := range hidden {
		s = h.ReplaceAllString(s, " ")
	}
	s = cells.ReplaceAllString(s, " | ")
	s = breaks.ReplaceAllString(s, "\n")
	s = html.UnescapeString(tags.ReplaceAllString(s, ""))
	s = spaces.ReplaceAllString(s, " ")
	return strings.TrimSpace(blank.ReplaceAllString(s, "\n\n"))
}
