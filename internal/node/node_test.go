package node

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/syhgorath/agatha/internal/userconf"
)

func write(t *testing.T, body string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "nodes.json")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil { // umask'tan bağımsız
		t.Fatal(err)
	}
	return p
}

func TestLoad(t *testing.T) {
	ws := t.TempDir()
	if err := os.Mkdir(filepath.Join(ws, "alt"), 0o755); err != nil {
		t.Fatal(err)
	}
	c, err := Load(write(t, `{"nodes":{"web":{"host":"deploy@10.0.0.1","dir":"/srv/app","workspaces":["`+ws+`"]},"db":{"host":"ssh://a@b:2222","dir":"/srv"}}}`, 0o600))
	if err != nil {
		t.Fatal(err)
	}
	names := func(root string) string {
		var out []string
		for _, n := range c.ForWorkspace(root) {
			out = append(out, n.Name)
		}
		return strings.Join(out, " ")
	}
	if got := names(filepath.Join(ws, "alt")); got != "db web" {
		t.Errorf("inside the workspace: %q", got)
	}
	if got := names(t.TempDir()); got != "db" {
		t.Errorf("elsewhere: %q", got)
	}
	for _, p := range []string{"", filepath.Join(ws, "yok.json")} {
		if c, err := Load(p); c != nil || err != nil || c.ForWorkspace(ws) != nil {
			t.Errorf("Load(%q) = %v, %v", p, c, err)
		}
	}
	if _, err := Load(write(t, `{"nodes":{}}`, 0o666)); !errors.Is(err, userconf.ErrInsecure) {
		t.Errorf("world-writable file: %v", err)
	}
}

func TestLoadRejects(t *testing.T) {
	for body, want := range map[string]string{
		`{"nodes":{"a_b":{"host":"h","dir":"/x"}}}`:                  "name must be",
		`{"nodes":{"a":{"host":"-oProxyCommand=x","dir":"/x"}}}`:     "invalid host",
		`{"nodes":{"a":{"host":"h; ls","dir":"/x"}}}`:                "invalid host",
		`{"nodes":{"a":{"dir":"/x"}}}`:                               "invalid host",
		`{"nodes":{"a":{"host":"h","dir":"~/x"}}}`:                   "absolute path",
		`{"nodes":{"a":{"host":"h","dir":"/x","workspaces":[" "]}}}`: "empty workspace",
		`{"nodes":{"a":{"host":"h","dir":"/x","password":"gizli"}}}`: "unknown field",
	} {
		if _, err := Load(write(t, body, 0o600)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", body, err)
		}
	}
}
