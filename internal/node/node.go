// Package node, kullanıcının tanımladığı uzak SSH makineleridir (düğümler).
//
// Bağlantıyı sistemdeki ssh programı kurar: ~/.ssh/config, ssh-agent ve
// known_hosts olduğu gibi geçerlidir ve agentd hiçbir özel anahtarı okumaz.
package node

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/syhgorath/agatha/internal/userconf"
)

// Config, ~/.agentd/nodes.json dosyasının içeriğidir.
//
//	{
//	  "nodes": {
//	    "web": {
//	      "host": "deploy@10.0.1.24",
//	      "dir": "/srv/app",
//	      "workspaces": ["~/Developer/app"]
//	    }
//	  }
//	}
type Config struct {
	Nodes map[string]Node `json:"nodes"`
}

// Node, tek bir uzak makinedir.
type Node struct {
	Name string `json:"-"`
	// Host, ssh'a verilen hedeftir: "kullanıcı@makine", ~/.ssh/config'teki bir
	// takma ad ya da "ssh://kullanıcı@makine:port".
	Host string `json:"host"`
	// Dir, komutların çalıştığı mutlak dizindir.
	Dir string `json:"dir"`
	// Workspaces doluysa düğüm yalnızca bu dizinlerdeki oturumlarda açılır.
	Workspaces []string `json:"workspaces,omitempty"`
}

var (
	nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,31}$`)
	// hostRE: "-" ile başlayan bir hedefi ssh seçenek sayardı.
	hostRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.@:/%\[\]-]*$`)
)

// Load, yapılandırmayı okur. Dosya yoksa ya da path boşsa (nil, nil) döner.
func Load(path string) (*Config, error) {
	if path == "" {
		return nil, nil
	}
	var c Config
	if ok, err := userconf.Load(path, &c); err != nil || !ok {
		return nil, err
	}
	if err := c.validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &c, nil
}

func (c *Config) validate() error {
	for name, n := range c.Nodes {
		switch {
		case !nameRE.MatchString(name):
			return fmt.Errorf("node %q: name must be 1-32 letters, digits or '-'", name)
		case !hostRE.MatchString(n.Host):
			return fmt.Errorf("node %q: invalid host %q", name, n.Host)
		case !path.IsAbs(n.Dir):
			return fmt.Errorf("node %q: dir must be an absolute path on the remote machine, got %q", name, n.Dir)
		case slices.ContainsFunc(n.Workspaces, func(w string) bool { return strings.TrimSpace(w) == "" }):
			return fmt.Errorf("node %q: empty workspace path", name)
		}
		n.Name = name
		c.Nodes[name] = n
	}
	return nil
}

// ForWorkspace, root'ta çalışan bir oturumun düğümlerini ada göre sıralı döner.
func (c *Config) ForWorkspace(root string) []Node {
	if c == nil {
		return nil
	}
	var out []Node
	for _, n := range c.Nodes {
		if userconf.InWorkspace(n.Workspaces, root) {
			out = append(out, n)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Command, düğümde kalıcı bir bash açan ssh komutudur.
func (n Node) Command() []string {
	return []string{"ssh", "-tt",
		"-e", "none", // komuttaki "~." bağlantıyı kapatmasın
		"-o", "BatchMode=yes", // parola ve onay sorusu yok
		"-o", "StrictHostKeyChecking=yes", // tanınmayan makineye bağlanma
		"-o", "ForwardAgent=no", "-o", "ForwardX11=no", "-o", "ClearAllForwardings=yes",
		"-o", "RemoteCommand=none",
		"-o", "ConnectTimeout=10", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3",
		"--", n.Host,
		"exec env PS1= PS2= PROMPT_COMMAND= HISTFILE=/dev/null TERM=dumb PAGER=cat GIT_PAGER=cat bash --noprofile --norc --noediting"}
}
