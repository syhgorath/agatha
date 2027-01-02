// Package plugin, kullanıcının eklentilerini ajana araç olarak sunar. Eklenti,
// içinde bir plugin.json ve herhangi bir dilde yazılmış programlar bulunan bir
// klasördür (~/.agentd/plugins/<ad>/). Program argümanları standart girdiden
// JSON olarak alır, sonucu standart çıktıya yazar; sıfırdan farklı çıkış kodu
// hatadır.
//
// Güvenlik: plugin.json eklentiyi yazan kişinindir ve hiçbir yetki veremez.
// Eklentinin açık olup olmadığı, onaysız çalışan araçları ve göreceği ortam
// değişkenleri kullanıcının plugins.json dosyasındadır.
package plugin

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/syhgorath/agatha/internal/userconf"
)

// ManifestName, eklentiyi tanımlayan dosyanın adıdır.
const ManifestName = "plugin.json"

const (
	// DefaultTimeout ve MaxTimeout, tek bir araç çağrısının süre sınırlarıdır.
	DefaultTimeout = 30 * time.Second
	MaxTimeout     = 10 * time.Minute

	maxTools           = 32
	maxDescriptionRune = 1024
	maxFuncNameLen     = 64 // OpenAI uyumlu API'lerin fonksiyon adı sınırı
)

// FuncPrefix, eklenti araçlarının model tarafındaki ad önekidir; yerleşik bir
// aracın adını alamazlar.
const FuncPrefix = "plugin__"

// Manifest, plugin.json'un içeriğidir.
//
//	{
//	  "name": "hava",
//	  "description": "Hava durumu",
//	  "env": ["HAVA_ANAHTARI"],
//	  "tools": [{
//	    "name": "hava_durumu",
//	    "description": "Bir şehrin güncel hava durumunu döner",
//	    "command": ["python3", "hava.py"],
//	    "params": {"sehir": "Şehir adı"}
//	  }]
//	}
type Manifest struct {
	Name        string `json:"name"`
	Version     string `json:"version,omitempty"`
	Description string `json:"description,omitempty"`
	// Env, eklentinin istediği ortam değişkenlerinin adlarıdır; kullanıcı
	// eklentiyi açarken izin vermedikçe geçmez.
	Env   []string   `json:"env,omitempty"`
	Tools []ToolSpec `json:"tools"`
}

// ToolSpec, eklentinin tek bir aracıdır.
type ToolSpec struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// Command, eklenti klasöründe çalışır. Klasördeki bir program "./ad" yazılır.
	Command    []string         `json:"command"`
	Params     map[string]Param `json:"params,omitempty"`
	TimeoutSec int              `json:"timeout_sec,omitempty"`
}

// Param, aracın bir parametresidir. plugin.json'da kısaca yalnızca açıklaması
// yazılabilir: o zaman zorunlu bir metindir.
type Param struct {
	Type        string   `json:"type,omitempty"` // string (varsayılan) | integer | number | boolean
	Description string   `json:"description,omitempty"`
	Optional    bool     `json:"optional,omitempty"`
	Enum        []string `json:"enum,omitempty"`
}

func (p *Param) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '"' {
		*p = Param{Type: "string"}
		return json.Unmarshal(data, &p.Description)
	}
	type plain Param
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode((*plain)(p)); err != nil {
		return err
	}
	if p.Type == "" {
		p.Type = "string"
	}
	return nil
}

var (
	nameRE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,31}$`) // '_' yok: fonksiyon adındaki ayırıcıyla karışmasın
	toolRE  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*$`)
	paramRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// ValidName, adın eklenti (ve klasör) adı olabileceğini söyler.
func ValidName(name string) bool { return nameRE.MatchString(name) }

// FuncName, aracın modele verilen fonksiyon adıdır.
func FuncName(plugin, tool string) string { return FuncPrefix + plugin + "__" + tool }

// PermissionKey, aracın onay kartında görünen adıdır.
func PermissionKey(plugin, tool string) string { return "plugin:" + plugin + ":" + tool }

// ReadManifest, dir klasöründeki plugin.json'u okur ve denetler.
func ReadManifest(dir string) (*Manifest, error) {
	var m Manifest
	path := filepath.Join(dir, ManifestName)
	ok, err := userconf.Load(path, &m)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("%s bulunamadı: %s", ManifestName, dir)
	}
	if err := m.validate(dir); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &m, nil
}

func (m *Manifest) validate(dir string) error {
	if !ValidName(m.Name) {
		return fmt.Errorf("geçersiz ad %q: en fazla 32 harf, rakam ya da '-' (Türkçe harf ve '_' olmaz)", m.Name)
	}
	for _, e := range m.Env {
		if !paramRE.MatchString(e) {
			return fmt.Errorf("env yalnızca değişken adı içerir, değer içermez: %q", e)
		}
	}
	if len(m.Tools) == 0 || len(m.Tools) > maxTools {
		return fmt.Errorf("tools 1-%d araç içermeli", maxTools)
	}
	seen := map[string]bool{}
	for _, t := range m.Tools {
		if err := t.validate(m.Name, dir); err != nil {
			return fmt.Errorf("araç %q: %w", t.Name, err)
		}
		if seen[t.Name] {
			return fmt.Errorf("araç %q iki kez tanımlı", t.Name)
		}
		seen[t.Name] = true
	}
	return nil
}

func (t *ToolSpec) validate(plugin, dir string) error {
	switch {
	case !toolRE.MatchString(t.Name):
		return errors.New("ad harfle başlamalı; harf, rakam, '_' ve '-' içerebilir (Türkçe harf olmaz)")
	case len(FuncName(plugin, t.Name)) > maxFuncNameLen:
		return errors.New("ad çok uzun")
	case strings.TrimSpace(t.Description) == "":
		return errors.New("description gerekli: model aracı buna bakarak seçer")
	case utf8.RuneCountInString(t.Description) > maxDescriptionRune:
		return fmt.Errorf("description en fazla %d karakter olabilir", maxDescriptionRune)
	case len(t.Command) == 0 || strings.TrimSpace(t.Command[0]) == "":
		return errors.New(`command gerekli, ör. ["python3", "arac.py"]`)
	case t.TimeoutSec < 0 || time.Duration(t.TimeoutSec)*time.Second > MaxTimeout:
		return fmt.Errorf("timeout_sec 0-%d arasında olmalı", int(MaxTimeout/time.Second))
	}
	prog := t.Command[0]
	if strings.Contains(prog, "/") {
		if !filepath.IsAbs(prog) && !filepath.IsLocal(prog) {
			return fmt.Errorf("command eklenti klasörünün dışına çıkıyor: %s", prog)
		}
	} else if _, err := os.Stat(filepath.Join(dir, prog)); err == nil {
		return fmt.Errorf("klasördeki programı \"./%s\" diye yaz", prog)
	}
	for name, p := range t.Params {
		if !paramRE.MatchString(name) {
			return fmt.Errorf("geçersiz parametre adı %q (Türkçe harf ve boşluk olmaz)", name)
		}
		if !slices.Contains([]string{"string", "integer", "number", "boolean"}, p.Type) {
			return fmt.Errorf("parametre %q: geçersiz type %q (string|integer|number|boolean)", name, p.Type)
		}
		if len(p.Enum) > 0 && p.Type != "string" {
			return fmt.Errorf("parametre %q: enum yalnızca string ile kullanılır", name)
		}
	}
	return nil
}

// runnable, aracın programının bu makinede çalıştırılabildiğini denetler.
func (t *ToolSpec) runnable(dir string) error {
	prog := t.Command[0]
	if !strings.Contains(prog, "/") {
		if _, err := exec.LookPath(prog); err != nil {
			return fmt.Errorf("araç %q: %s programı bulunamadı", t.Name, prog)
		}
		return nil
	}
	if !filepath.IsAbs(prog) {
		prog = filepath.Join(dir, prog)
	}
	info, err := os.Stat(prog)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("araç %q: %s yok", t.Name, prog)
	}
	if err != nil {
		return err
	}
	if info.IsDir() || info.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("araç %q: %s çalıştırılabilir değil; düzeltmek için: chmod +x %s", t.Name, prog, prog)
	}
	return nil
}

// secure, aracın klasördeki dosyalarını başkalarının değiştiremediğini denetler.
func (t *ToolSpec) secure(dir string) error {
	for _, a := range t.Command {
		if filepath.IsAbs(a) || !filepath.IsLocal(a) {
			continue
		}
		if err := userconf.CheckMode(filepath.Join(dir, a)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

func (t *ToolSpec) timeout() time.Duration {
	if t.TimeoutSec > 0 {
		return time.Duration(t.TimeoutSec) * time.Second
	}
	return DefaultTimeout
}

func (t *ToolSpec) paramNames() []string {
	names := make([]string, 0, len(t.Params))
	for n := range t.Params {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// schema, parametrelerin modele verilen JSON şemasıdır.
func (t *ToolSpec) schema() map[string]any {
	props, required := map[string]any{}, []string{}
	for _, n := range t.paramNames() {
		p := t.Params[n]
		prop := map[string]any{"type": p.Type}
		if p.Description != "" {
			prop["description"] = p.Description
		}
		if len(p.Enum) > 0 {
			prop["enum"] = p.Enum
		}
		props[n] = prop
		if !p.Optional {
			required = append(required, n)
		}
	}
	return map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}
}

// check, argümanları program çalışmadan denetler. Hata modele gider: küçük
// modeller açık bir hatadan sonra çağrıyı düzeltip yineler.
func (t *ToolSpec) check(args map[string]any) error {
	for n := range args {
		if _, ok := t.Params[n]; !ok {
			return fmt.Errorf("INVALID_ARGS: unknown parameter %q; parameters: %s", n, strings.Join(t.paramNames(), ", "))
		}
	}
	for _, n := range t.paramNames() {
		p := t.Params[n]
		v, ok := args[n]
		if !ok || v == nil {
			if p.Optional {
				continue
			}
			return fmt.Errorf("INVALID_ARGS: missing required parameter %q (%s)", n, p.Type)
		}
		good := false
		switch x := v.(type) {
		case string:
			good = p.Type == "string"
			if good && len(p.Enum) > 0 && !slices.Contains(p.Enum, x) {
				return fmt.Errorf("INVALID_ARGS: %q must be one of: %s", n, strings.Join(p.Enum, ", "))
			}
		case float64:
			good = p.Type == "number" || p.Type == "integer" && x == math.Trunc(x)
		case bool:
			good = p.Type == "boolean"
		}
		if !good {
			return fmt.Errorf("INVALID_ARGS: %q must be of type %s", n, p.Type)
		}
	}
	return nil
}
