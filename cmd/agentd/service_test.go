package main

import (
	"context"
	"encoding/xml"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var tricky = service{
	command: []string{"/Uygulamalar/A & B/agentd", "serve", "--model", `50% <"x"> $HOME \n`},
	env:     []string{"PATH=/opt/a b/bin:/usr/bin", "AGENTD_X=100%"},
	log:     "/tmp/a&b.log",
}

func TestLaunchdFile(t *testing.T) {
	unit, _, err := tricky.render("darwin")
	if err != nil {
		t.Fatal(err)
	}
	var strs []string
	for d := xml.NewDecoder(strings.NewReader(unit)); ; {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("invalid XML: %v\n%s", err, unit)
		}
		if s, ok := tok.(xml.StartElement); ok && s.Name.Local == "string" {
			var v string
			if err := d.DecodeElement(&v, &s); err != nil {
				t.Fatal(err)
			}
			strs = append(strs, v)
		}
	}
	want := slices.Concat([]string{"agentd"}, tricky.command, []string{"/opt/a b/bin:/usr/bin", "100%", tricky.log, tricky.log})
	if !slices.Equal(strs, want) {
		t.Errorf("strings = %q\nwant %q", strs, want)
	}
	// Log kokpitin anahtarını taşır: yalnızca sahibine açık oluşmalı (077).
	if !strings.Contains(unit, "<key>Umask</key><integer>63</integer>") {
		t.Error("no umask")
	}
	if plutil, err := exec.LookPath("plutil"); err == nil {
		f := filepath.Join(t.TempDir(), "a.plist")
		os.WriteFile(f, []byte(unit), 0o600)
		if out, err := exec.Command(plutil, "-lint", f).CombinedOutput(); err != nil {
			t.Errorf("plutil: %s", out)
		}
	}
}

// systemd %'yi belirteç, $'ı değişken sayar; ikisi de kaçırılmalı.
func TestSystemdFile(t *testing.T) {
	unit, _, err := tricky.render("linux")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`ExecStart="/Uygulamalar/A & B/agentd" "serve" "--model" "50%% <\"x\"> $$HOME \\n"` + "\n",
		`Environment="PATH=/opt/a b/bin:/usr/bin"` + "\n",
		`Environment="AGENTD_X=100%%"` + "\n",
		"UMask=0077\n", "Restart=on-failure\n", "WantedBy=default.target\n",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("missing %s in\n%s", want, unit)
		}
	}
}

func TestServiceRefusesControlCharacters(t *testing.T) {
	s := tricky
	s.env = []string{"PATH=/bin\nExecStartPre=/bin/x"}
	if unit, _, err := s.render("linux"); err == nil {
		t.Errorf("injected line accepted:\n%s", unit)
	}
	if _, _, err := tricky.render("windows"); err == nil {
		t.Error("windows accepted")
	}
}

func TestServiceCommand(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-abc123xyz")
	t.Setenv("AGENTD_OLLAMA_MODEL", "qwen3:14b")
	e, out, errOut := env("", false)
	if code := run(context.Background(), []string{"service", "--web"}, e); code != 0 {
		t.Fatalf("code = %d %s", code, errOut)
	}
	if !strings.Contains(out.String(), "--web") || !strings.Contains(out.String(), "qwen3:14b") || !strings.Contains(out.String(), "PATH") {
		t.Errorf("unit:\n%s", out)
	}
	if strings.Contains(out.String()+errOut.String(), "abc123xyz") || !strings.Contains(errOut.String(), "OPENAI_API_KEY") {
		t.Errorf("key must be mentioned by name only:\n%s", errOut)
	}
	for _, args := range [][]string{{"service", "--yok"}, {"service", "install"}} {
		e, out, _ := env("", false)
		if code := run(context.Background(), args, e); code != 2 || out.Len() != 0 {
			t.Errorf("%v: code = %d, out %q", args, code, out)
		}
	}
}
