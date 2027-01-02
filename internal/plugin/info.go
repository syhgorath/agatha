package plugin

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Info, bir eklentinin web kokpitinde gösterilen halidir.
type Info struct {
	Name        string     `json:"name"`
	Version     string     `json:"version,omitempty"`
	Description string     `json:"description,omitempty"`
	Known       bool       `json:"known"` // kullanıcı daha önce açmış ya da kapatmış
	Enabled     bool       `json:"enabled"`
	Problem     string     `json:"problem,omitempty"`
	Workspaces  []string   `json:"workspaces,omitempty"`
	Tools       []InfoTool `json:"tools,omitempty"`
	// NotGranted ve Unset: bkz. MissingEnv.
	NotGranted []string `json:"not_granted,omitempty"`
	Unset      []string `json:"unset,omitempty"`
	// Digest, gösterilen içeriğin özetidir; açma isteği bunu geri verir.
	Digest string `json:"digest,omitempty"`
}

// InfoTool, Info'daki bir araçtır.
type InfoTool struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Command     string `json:"command"`
	Allowed     bool   `json:"allowed"` // onaysız çalışır
}

// Info, eklentiyi gösterilecek hale getirir; metinleri eklentinin yazarındandır.
func (p *Plugin) Info(getenv func(string) (string, bool)) Info {
	i := Info{Name: p.Name, Known: p.Known, Enabled: p.Enabled, Workspaces: p.Workspaces}
	if p.Problem != nil {
		i.Problem = p.Problem.Error()
	}
	if p.Manifest == nil {
		return i
	}
	i.Version, i.Description, i.Digest = oneLine(p.Manifest.Version), oneLine(p.Manifest.Description), p.Manifest.Digest()
	for _, t := range p.Manifest.Tools {
		i.Tools = append(i.Tools, InfoTool{Name: t.Name, Description: oneLine(t.Description),
			Command: oneLine(strings.Join(t.Command, " ")), Allowed: slices.Contains(p.Allow, t.Name)})
	}
	i.NotGranted, i.Unset = p.MissingEnv(getenv)
	return i
}

// Digest, plugin.json içeriğinin özetidir.
func (m *Manifest) Digest() string {
	data, _ := json.Marshal(m)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Granted, eklentiyi açık ve istediği bütün ortam değişkenlerine izinli yapan
// karardır; kullanıcının öbür kararları değişmez.
func (p *Plugin) Granted() Settings {
	s := p.Settings
	s.Enabled = true
	notGranted, _ := p.MissingEnv(func(string) (string, bool) { return "", false })
	s.Env = append(slices.Clone(s.Env), notGranted...)
	return s
}

// ErrChanged, kullanıcının gördüğü eklenti bu arada değiştiyse döner.
var ErrChanged = errors.New("eklenti bu ekran açıldıktan sonra değişti; yeni halini inceleyip yeniden dene")

// Enable, eklentiyi kullanıcının gördüğü haliyle açar: digest o halin özetidir.
func Enable(dir, name, digest string) error {
	p, err := Find(dir, name)
	if err != nil {
		return err
	}
	if p.Problem != nil {
		return fmt.Errorf("eklenti kullanılamaz: %w", p.Problem)
	}
	if p.Manifest.Digest() != digest {
		return ErrChanged
	}
	s := p.Granted()
	return Save(dir, name, &s)
}

// Disable, eklentiyi kapatır; dosyaları ve öbür kararlar kalır.
func Disable(dir, name string) error {
	p, err := Find(dir, name)
	if err != nil {
		return err
	}
	p.Settings.Enabled = false
	return Save(dir, name, &p.Settings)
}
