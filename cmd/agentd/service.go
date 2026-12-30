package main

import (
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"
	"unicode"
)

// runService, daemon'ı oturum açılınca başlatan servis dosyasını yazdırır:
// macOS'ta launchd, Linux'ta systemd (kullanıcı servisi). Kurulumu kendisi
// yapmaz; komutlar stderr'e yazılır, dosya stdout'a.
//
//	agentd service --web > ~/Library/LaunchAgents/agentd.plist
func runService(args []string, env runEnv) int {
	fl := flag.NewFlagSet("agentd service", flag.ContinueOnError)
	fl.SetOutput(env.stderr)
	_, _, _, common := addServeFlags(fl)
	if err := fl.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fl.NArg() > 0 {
		fmt.Fprintf(env.stderr, "beklenmeyen argüman %q; yalnızca agentd serve bayrakları verilebilir\n", fl.Arg(0))
		return 2
	}
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(env.stderr, err)
		return 1
	}
	s := service{command: append([]string{exe, "serve"}, args...), env: serviceEnv(os.Environ()), log: dataPath("serve.log")}
	unit, help, err := s.render(runtime.GOOS)
	if err != nil {
		fmt.Fprintln(env.stderr, err)
		return 1
	}
	fmt.Fprint(env.stdout, unit)
	fmt.Fprint(env.stderr, help)
	for _, name := range []string{*common.apiKeyEnv, *common.strongKeyEnv} {
		if name != "" && os.Getenv(name) != "" {
			fmt.Fprintf(env.stderr, "\n! %s bu dosyaya yazılmadı (gizli bilgi); servis onu görmez.\n", name)
		}
	}
	return 0
}

type service struct {
	command, env []string // env: AD=değer
	log          string
}

// serviceEnv, servisin ihtiyaç duyduğu ortamı seçer. Servisler kabuk
// ayarlarını okumaz: PATH olmadan go, git ve npm bulunamazdı. API anahtarları
// alınmaz.
func serviceEnv(environ []string) []string {
	var out []string
	for _, kv := range environ {
		if strings.HasPrefix(kv, "PATH=") || strings.HasPrefix(kv, "AGENTD_") {
			out = append(out, kv)
		}
	}
	slices.Sort(out)
	return out
}

const launchdHelp = `
Kurmak için (aynı bayraklarla):
  mkdir -p ~/.agentd ~/Library/LaunchAgents
  agentd service > ~/Library/LaunchAgents/agentd.plist
  launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/agentd.plist
Durdurup kaldırmak için:
  launchctl bootout gui/$(id -u)/agentd
Çıktısı (--web verildiyse kokpitin adresi de) ~/.agentd/serve.log dosyasındadır.
`

const systemdHelp = `
Kurmak için (aynı bayraklarla):
  mkdir -p ~/.config/systemd/user
  agentd service > ~/.config/systemd/user/agentd.service
  systemctl --user daemon-reload
  systemctl --user enable --now agentd
Durdurup kaldırmak için:
  systemctl --user disable --now agentd
Çıktısı (--web verildiyse kokpitin adresi de): journalctl --user -u agentd
`

func (s service) render(goos string) (unit, help string, err error) {
	for _, v := range slices.Concat(s.command, s.env) {
		if strings.ContainsFunc(v, unicode.IsControl) {
			return "", "", fmt.Errorf("servis dosyasına yazılamayan karakter: %q", v)
		}
	}
	switch goos {
	case "darwin":
		return s.launchd(), launchdHelp, nil
	case "linux":
		return s.systemd(), systemdHelp, nil
	}
	return "", "", fmt.Errorf("%s için servis dosyası yok", goos)
}

func (s service) launchd() string {
	esc := func(v string) string {
		var b strings.Builder
		_ = xml.EscapeText(&b, []byte(v))
		return b.String()
	}
	var b strings.Builder
	b.WriteString(xml.Header + `<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>agentd</string>
  <key>ProgramArguments</key>
  <array>
`)
	for _, a := range s.command {
		fmt.Fprintf(&b, "    <string>%s</string>\n", esc(a))
	}
	b.WriteString("  </array>\n  <key>EnvironmentVariables</key>\n  <dict>\n")
	for _, kv := range s.env {
		k, v, _ := strings.Cut(kv, "=")
		fmt.Fprintf(&b, "    <key>%s</key><string>%s</string>\n", esc(k), esc(v))
	}
	// Umask 63 = 077: log kokpitin anahtarını taşıyabilir.
	fmt.Fprintf(&b, `  </dict>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
  <key>Umask</key><integer>63</integer>
  <key>StandardOutPath</key><string>%[1]s</string>
  <key>StandardErrorPath</key><string>%[1]s</string>
</dict>
</plist>
`, esc(s.log))
	return b.String()
}

func (s service) systemd() string {
	quote := func(v string) string {
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`).Replace(v) + `"`
	}
	var b strings.Builder
	b.WriteString("[Unit]\nDescription=Agatha daemon (agentd)\n\n[Service]\nExecStart=")
	for i, a := range s.command {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(strings.ReplaceAll(quote(a), "$", "$$"))
	}
	b.WriteByte('\n')
	for _, kv := range s.env {
		b.WriteString("Environment=" + quote(kv) + "\n")
	}
	b.WriteString("Restart=on-failure\nRestartSec=10\nUMask=0077\n\n[Install]\nWantedBy=default.target\n")
	return b.String()
}
