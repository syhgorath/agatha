package plugin

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	"github.com/syhgorath/agatha/internal/userconf"
)

// stateName, kullanıcının eklentilere verdiği izinlerin dosyasıdır.
const stateName = "plugins.json"

// Settings, kullanıcının bir eklenti için kararlarıdır.
type Settings struct {
	Enabled bool `json:"enabled"`
	// Workspaces doluysa eklenti yalnızca bu dizinlerde (ve altlarında) açılır.
	Workspaces []string `json:"workspaces,omitempty"`
	// Allow'daki araçlar onaysız çalışır; diğerleri her çağrıda onay ister.
	Allow []string `json:"allow,omitempty"`
	// Env, eklentiye geçen ortam değişkenleridir ("AD" ya da "AD=değer").
	Env []string `json:"env,omitempty"`
}

type state struct {
	Plugins map[string]Settings `json:"plugins"`
}

// Plugin, eklentiler dizinindeki bir eklentidir.
type Plugin struct {
	Name     string
	Dir      string
	Manifest *Manifest // Problem doluysa nil olabilir
	Settings
	Known   bool  // kullanıcı bu eklenti için bir karar vermiş
	Problem error // eklentinin kullanılamama nedeni
}

// MissingEnv, eklentinin isteyip de alamayacağı ortam değişkenlerini döner:
// izin verilmemiş olanlar ve izinli ama agentd'nin ortamında tanımsız olanlar.
func (p *Plugin) MissingEnv(getenv func(string) (string, bool)) (notGranted, unset []string) {
	granted := map[string]bool{}
	for _, e := range p.Env {
		k, _, _ := strings.Cut(e, "=")
		granted[k] = true
	}
	if p.Manifest != nil {
		for _, e := range p.Manifest.Env {
			if !granted[e] {
				notGranted = append(notGranted, e)
			}
		}
	}
	_, unset = userconf.Environ(p.Env, getenv)
	return notGranted, unset
}

func loadState(dir string) (state, error) {
	s := state{}
	_, err := userconf.Load(filepath.Join(dir, stateName), &s)
	if s.Plugins == nil {
		s.Plugins = map[string]Settings{}
	}
	return s, err
}

// Load, dir'deki eklentileri ada göre sıralı döner. dir boş ya da yoksa liste
// boştur. Açılmamış eklentiler de listededir.
func Load(dir string) ([]*Plugin, error) {
	if dir == "" {
		return nil, nil
	}
	if err := userconf.CheckMode(dir); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	st, err := loadState(dir)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []*Plugin
	for _, e := range entries {
		link := e.Type()&fs.ModeSymlink != 0
		if strings.HasPrefix(e.Name(), ".") || !e.IsDir() && !link {
			continue
		}
		p := &Plugin{Name: e.Name(), Dir: filepath.Join(dir, e.Name())}
		p.Settings, p.Known = st.Plugins[p.Name]
		if link {
			// Bağın gösterdiği yer ajanın yazabildiği bir proje olabilir.
			p.Problem = errors.New("sembolik bağ kullanılamaz; klasörü kopyalamak için: agentd plugin add <klasör>")
		} else {
			p.Manifest, p.Problem = readInstalled(p)
		}
		out = append(out, p)
	}
	return out, nil
}

func readInstalled(p *Plugin) (*Manifest, error) {
	if err := userconf.CheckMode(p.Dir); err != nil {
		return nil, err
	}
	m, err := ReadManifest(p.Dir)
	if err != nil {
		return nil, err
	}
	if m.Name != p.Name {
		return nil, fmt.Errorf("klasörün adı %q, %s içindeki ad %q; aynı olmalı", p.Name, ManifestName, m.Name)
	}
	for _, t := range m.Tools {
		if err := errors.Join(t.secure(p.Dir), t.runnable(p.Dir)); err != nil {
			return m, err
		}
	}
	return m, nil
}

// Find, adı verilen eklentiyi döner.
func Find(dir, name string) (*Plugin, error) {
	list, err := Load(dir)
	if err != nil {
		return nil, err
	}
	for _, p := range list {
		if p.Name == name {
			return p, nil
		}
	}
	return nil, fmt.Errorf("eklenti yok: %s", name)
}

// Save, kullanıcının name için kararını yazar; s nil ise siler.
func Save(dir, name string, s *Settings) error {
	st, err := loadState(dir)
	if err != nil {
		return err
	}
	if s == nil {
		delete(st.Plugins, name)
	} else {
		st.Plugins[name] = *s
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".plugins-*") // 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(append(data, '\n'))
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, stateName))
}

// Remove, eklentiyi ve kullanıcının onunla ilgili kararını siler.
func Remove(dir, name string) error {
	p, err := Find(dir, name)
	if err != nil {
		return err
	}
	if err := Save(dir, name, nil); err != nil {
		return err
	}
	return os.RemoveAll(p.Dir) // sembolik bağda yalnızca bağ silinir
}

// Kopyalama sınırları: yanlış klasör (ör. ev dizini) verilirse disk dolmasın.
const (
	maxCopyFiles = 20000
	maxCopyBytes = 256 << 20
)

// Staged, kopyalanmış ama henüz kurulmamış eklentidir. Kullanıcıya gösterilen
// ve kurulan dosyalar aynıdır: kaynak bu arada değişse de etkilemez.
type Staged struct {
	Manifest *Manifest
	dir, tmp string
}

// Stage, src klasöründeki eklentiyi dir içine, görünmeyen bir ada kopyalar.
func Stage(dir, src string) (*Staged, error) {
	if _, err := os.Stat(filepath.Join(src, ManifestName)); err != nil {
		return nil, fmt.Errorf("%s bulunamadı: %s", ManifestName, src)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp(dir, ".kurulum-*")
	if err != nil {
		return nil, err
	}
	s := &Staged{dir: dir, tmp: tmp}
	if err := copyTree(tmp, src); err != nil {
		s.Discard()
		return nil, err
	}
	if s.Manifest, err = ReadManifest(tmp); err != nil {
		s.Discard()
		return nil, errors.New(strings.ReplaceAll(err.Error(), tmp, src))
	}
	return s, nil
}

// Discard, kurulmamış kopyayı siler; Commit'ten sonra etkisizdir.
func (s *Staged) Discard() { _ = os.RemoveAll(s.tmp) }

// Commit, kopyayı kurar; aynı adlı eklentinin yerine geçer.
func (s *Staged) Commit(set Settings) error {
	target := filepath.Join(s.dir, s.Manifest.Name)
	old := s.tmp + ".eski"
	replaced := false
	if _, err := os.Lstat(target); err == nil {
		// Yeni dosyalar eski izinlerle bir an bile çalışmasın.
		if err := Save(s.dir, s.Manifest.Name, &Settings{}); err != nil {
			return err
		}
		if err := os.Rename(target, old); err != nil {
			return err
		}
		replaced = true
	}
	if err := os.Rename(s.tmp, target); err != nil {
		if replaced {
			err = errors.Join(err, os.Rename(old, target))
		}
		return err
	}
	if replaced {
		_ = os.RemoveAll(old)
	}
	return Save(s.dir, s.Manifest.Name, &set)
}

func copyTree(dst, src string) error {
	src, err := filepath.EvalSymlinks(src)
	if err != nil {
		return err
	}
	files, size := 0, int64(0)
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		to := filepath.Join(dst, rel)
		switch {
		case rel == ".":
			return nil
		case d.Name() == ".git":
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		case d.IsDir():
			return os.Mkdir(to, 0o700)
		case !d.Type().IsRegular():
			return fmt.Errorf("yalnızca sıradan dosyalar kopyalanır (sembolik bağ olamaz): %s", path)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		files++
		if size += info.Size(); files > maxCopyFiles || size > maxCopyBytes {
			return fmt.Errorf("klasör çok büyük (en fazla %d dosya, %d MB): %s", maxCopyFiles, maxCopyBytes>>20, src)
		}
		mode := fs.FileMode(0o600)
		if info.Mode().Perm()&0o111 != 0 {
			mode = 0o700
		}
		return copyFile(to, path, mode)
	})
}

func copyFile(dst, src string, mode fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}

const templateScript = `import json
import sys

# Agatha parametreleri standart girdiden JSON olarak verir.
args = json.load(sys.stdin)

# Yazdırdığın her şey modele gider. Hata için: sys.exit("açıklama")
# Projenin klasörü: os.environ["AGENTD_WORKSPACE"]
print(f"Merhaba {args['isim']}!")
`

// Create, dir içinde çalışan bir örnek eklenti oluşturur ve açar.
func Create(dir, name string) (string, error) {
	if !ValidName(name) {
		return "", fmt.Errorf("geçersiz ad %q: en fazla 32 harf, rakam ya da '-' (Türkçe harf ve '_' olmaz)", name)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	target := filepath.Join(dir, name)
	if err := os.Mkdir(target, 0o700); errors.Is(err, fs.ErrExist) {
		return "", fmt.Errorf("zaten var: %s", target)
	} else if err != nil {
		return "", err
	}
	m := Manifest{Name: name, Description: "Örnek eklenti", Tools: []ToolSpec{{
		Name: "selamla", Description: "Adı verilen kişiyi selamlar.",
		Command: []string{"python3", "arac.py"},
		Params:  map[string]Param{"isim": {Type: "string", Description: "Selamlanacak kişinin adı"}},
	}}}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return "", err
	}
	return target, errors.Join(
		os.WriteFile(filepath.Join(target, ManifestName), append(data, '\n'), 0o600),
		os.WriteFile(filepath.Join(target, "arac.py"), []byte(templateScript), 0o600),
		Save(dir, name, &Settings{Enabled: true}))
}

// Summary, eklentinin ne çalıştıracağını onay öncesi gösterilecek biçimde yazar.
func (m *Manifest) Summary() string {
	var b strings.Builder
	b.WriteString(m.Name)
	if m.Version != "" {
		b.WriteString(" " + oneLine(m.Version))
	}
	if m.Description != "" {
		b.WriteString(": " + oneLine(m.Description))
	}
	for _, t := range m.Tools {
		fmt.Fprintf(&b, "\n  araç %s: %s\n    çalıştırır: %s", t.Name, oneLine(t.Description), oneLine(strings.Join(t.Command, " ")))
	}
	if len(m.Env) > 0 {
		env := append([]string(nil), m.Env...)
		sort.Strings(env)
		fmt.Fprintf(&b, "\n  görmek istediği ortam değişkenleri: %s", strings.Join(env, ", "))
	}
	return b.String()
}

// oneLine, başkasının yazdığı metindeki satır sonu, denetim ve yön
// karakterlerini atar: onay öncesi gösterilen listeyi değiştiremesin.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, s)
}
