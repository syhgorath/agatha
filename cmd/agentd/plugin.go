package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/syhgorath/agatha/internal/plugin"
)

func pluginsFlag(fl *flag.FlagSet) *string {
	return fl.String("plugins-dir", envOr("AGENTD_PLUGINS_DIR", dataPath("plugins")), "eklentiler dizini (boş: kapalı; env AGENTD_PLUGINS_DIR)")
}

const pluginUsage = `Kullanım: agentd plugin [bayraklar] <komut>

  list                          eklentiler, araçları ve izinleri
  new <ad>                      çalışan bir örnek eklenti oluştur
  add <klasör>                  klasördeki eklentiyi kopyala ve aç (yenilemek için yeniden çalıştır)
  enable <ad>                   eklentiyi aç ya da izinlerini değiştir
  disable <ad>                  eklentiyi kapat (dosyaları kalır)
  run <ad> <araç> ['{"json"}']  aracı modelsiz dene
  remove <ad>                   eklentiyi sil

Bayraklar:`

// runPlugin, kullanıcının eklentilerini yönetir (internal/plugin).
func runPlugin(ctx context.Context, args []string, env runEnv) int {
	fl := flag.NewFlagSet("agentd plugin", flag.ContinueOnError)
	fl.SetOutput(env.stderr)
	dir := pluginsFlag(fl)
	yes := fl.Bool("yes", false, "onay sormadan uygula")
	allow := fl.String("allow", "", "add/enable: onaysız çalışacak araçlar, virgülle ayrılmış; boş değer izinleri kaldırır")
	workspaces := fl.String("workspaces", "", "add/enable: eklentinin açılacağı proje dizinleri, virgülle ayrılmış; boş değer: hepsi")
	workspace := fl.String("workspace", ".", "run: aracın çalışacağı proje dizini")
	fl.Usage = func() {
		fmt.Fprintln(env.stderr, pluginUsage)
		fl.PrintDefaults()
	}
	// Bayraklar alt komuttan önce ve sonra yazılabilir.
	var rest []string
	for left := args; ; {
		if err := fl.Parse(left); errors.Is(err, flag.ErrHelp) {
			return 0
		} else if err != nil {
			return 2
		}
		if fl.NArg() == 0 {
			break
		}
		rest, left = append(rest, fl.Arg(0)), fl.Args()[1:]
	}
	if len(rest) == 0 {
		rest = []string{"list"}
	}
	want := map[string][2]int{"list": {1, 1}, "new": {2, 2}, "add": {2, 2}, "enable": {2, 2}, "disable": {2, 2}, "remove": {2, 2}, "run": {3, 4}}
	if n, ok := want[rest[0]]; !ok || len(rest) < n[0] || len(rest) > n[1] {
		fl.Usage()
		return 2
	}
	if *dir == "" {
		fmt.Fprintln(env.stderr, "eklentiler dizini boş (--plugins-dir)")
		return 2
	}

	// apply, --allow ve --workspaces bayraklarını kullanıcının kararına işler.
	apply := func(m *plugin.Manifest, s *plugin.Settings) error {
		if flagSet(fl, "allow") {
			s.Allow = splitList(*allow)
			for _, a := range s.Allow {
				if !slices.ContainsFunc(m.Tools, func(t plugin.ToolSpec) bool { return t.Name == a }) {
					return fmt.Errorf("eklentide böyle bir araç yok: %s", a)
				}
			}
		}
		if flagSet(fl, "workspaces") {
			s.Workspaces = nil
			for _, w := range splitList(*workspaces) {
				if !strings.HasPrefix(w, "~") {
					abs, err := filepath.Abs(w)
					if err != nil {
						return err
					}
					w = abs
				}
				s.Workspaces = append(s.Workspaces, w)
			}
		}
		return nil
	}

	err := func() error {
		switch rest[0] {
		case "list":
			return listPlugins(*dir, env)
		case "new":
			path, err := plugin.Create(*dir, rest[1])
			if err != nil {
				return err
			}
			fmt.Fprintf(env.stdout, "oluşturuldu ve açıldı: %s\n\nDenemek için:\n  agentd plugin run %s selamla '{\"isim\": \"Ayşe\"}'\n\nKendi aracın için plugin.json ve arac.py dosyalarını düzenle.\n", path, rest[1])
			return nil
		case "add":
			st, err := plugin.Stage(*dir, rest[1])
			if err != nil {
				return err
			}
			defer st.Discard()
			s := plugin.Settings{Enabled: true, Env: st.Manifest.Env}
			question := "Bu eklenti kurulup açılsın mı?"
			if old, err := plugin.Find(*dir, st.Manifest.Name); err == nil {
				// Kod değişti: onaysız çalışma izni yeni koda geçmez.
				s.Workspaces = old.Workspaces
				question = "Kurulu eklentinin yerine geçsin mi?"
				if len(old.Allow) > 0 && !flagSet(fl, "allow") {
					question = "Kurulu eklentinin yerine geçsin mi? (Onaysız çalışma izinleri sıfırlanır.)"
				}
			}
			if err := apply(st.Manifest, &s); err != nil {
				return err
			}
			if err := askPlugin(env, st.Manifest, s, question, *yes); err != nil {
				return err
			}
			if err := st.Commit(s); err != nil {
				return err
			}
			fmt.Fprintln(env.stdout, "kuruldu ve açıldı:", st.Manifest.Name)
			if p, err := plugin.Find(*dir, st.Manifest.Name); err == nil && p.Problem != nil {
				fmt.Fprintln(env.stderr, "uyarı: henüz kullanılamaz:", p.Problem)
			}
			return nil
		}

		p, err := plugin.Find(*dir, rest[1])
		if err != nil {
			return err
		}
		switch rest[0] {
		case "enable":
			if p.Problem != nil {
				return p.Problem
			}
			s := p.Settings
			s.Enabled = true
			if err := apply(p.Manifest, &s); err != nil {
				return err
			}
			notGranted, _ := p.MissingEnv(os.LookupEnv)
			s.Env = append(slices.Clone(s.Env), notGranted...)
			if err := askPlugin(env, p.Manifest, s, "Bu eklenti açılsın mı?", *yes); err != nil {
				return err
			}
			if err := plugin.Save(*dir, p.Name, &s); err != nil {
				return err
			}
			fmt.Fprintln(env.stdout, "açıldı:", p.Name)
		case "disable":
			p.Settings.Enabled = false
			if err := plugin.Save(*dir, p.Name, &p.Settings); err != nil {
				return err
			}
			fmt.Fprintln(env.stdout, "kapatıldı:", p.Name)
		case "remove":
			if !*yes {
				if code := confirm(env, fmt.Sprintf("%s klasörü kalıcı olarak silinecek. Devam edilsin mi?", p.Dir)); code != 0 {
					return exitCode(code)
				}
			}
			if err := plugin.Remove(*dir, p.Name); err != nil {
				return err
			}
			fmt.Fprintln(env.stdout, "silindi:", p.Name)
		case "run":
			if p.Problem != nil {
				return p.Problem
			}
			if !p.Known {
				return fmt.Errorf("eklenti henüz açılmadı; önce: agentd plugin enable %s", p.Name)
			}
			root, err := filepath.Abs(*workspace)
			if err != nil {
				return err
			}
			t := p.Tool(rest[2], root)
			if t == nil {
				return fmt.Errorf("eklentide böyle bir araç yok: %s", rest[2])
			}
			out, err := t.Execute(ctx, strings.Join(rest[3:], ""))
			if err != nil {
				return err
			}
			fmt.Fprintln(env.stdout, out)
		}
		return nil
	}()
	var code exitCode
	switch {
	case errors.As(err, &code):
		return int(code)
	case err != nil:
		fmt.Fprintln(env.stderr, err)
		return 1
	}
	return 0
}

// exitCode, nedeni kullanıcıya zaten yazılmış bir çıkıştır.
type exitCode int

func (c exitCode) Error() string { return fmt.Sprintf("exit %d", int(c)) }

// askPlugin, eklentinin ne çalıştıracağını ve alacağı izinleri gösterip onay ister.
func askPlugin(env runEnv, m *plugin.Manifest, s plugin.Settings, question string, yes bool) error {
	fmt.Fprintln(env.stderr, m.Summary())
	if len(s.Allow) > 0 {
		fmt.Fprintln(env.stderr, "  ONAYSIZ çalışacak:", strings.Join(s.Allow, ", "))
	}
	if len(s.Workspaces) > 0 {
		fmt.Fprintln(env.stderr, "  yalnızca şu dizinlerde:", strings.Join(s.Workspaces, ", "))
	}
	if yes {
		return nil
	}
	if code := confirm(env, "Eklenti programları senin yetkilerinle çalışır; yalnızca güvendiğin eklentiyi aç.\n"+question); code != 0 {
		return exitCode(code)
	}
	return nil
}

func listPlugins(dir string, env runEnv) error {
	list, err := plugin.Load(dir)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		fmt.Fprintf(env.stdout, "eklenti yok: %s\nörnek oluşturmak için: agentd plugin new deneme\n", dir)
		return nil
	}
	for _, p := range list {
		status := "kapalı"
		switch {
		case !p.Known:
			status = "yeni, açmak için: agentd plugin enable " + p.Name
		case p.Enabled && p.Problem != nil:
			status = "açık ama kullanılamıyor"
		case p.Enabled:
			status = "açık"
		}
		fmt.Fprintf(env.stdout, "%s  (%s)\n", p.Name, status)
		if p.Problem != nil {
			fmt.Fprintln(env.stdout, "  sorun:", p.Problem)
		}
		if len(p.Workspaces) > 0 {
			fmt.Fprintln(env.stdout, "  yalnızca:", strings.Join(p.Workspaces, ", "))
		}
		if p.Manifest == nil {
			continue
		}
		for _, t := range p.Manifest.Tools {
			perm := "her çağrıda onay"
			if slices.Contains(p.Allow, t.Name) {
				perm = "onaysız"
			}
			fmt.Fprintf(env.stdout, "  %-40s %s\n", plugin.PermissionKey(p.Name, t.Name), perm)
		}
		if !p.Known {
			continue
		}
		notGranted, unset := p.MissingEnv(os.LookupEnv)
		if len(notGranted) > 0 {
			fmt.Fprintf(env.stdout, "  izin verilmemiş ortam değişkenleri: %s (agentd plugin enable %s)\n", strings.Join(notGranted, ", "), p.Name)
		}
		if len(unset) > 0 {
			fmt.Fprintln(env.stdout, "  tanımlı olmayan ortam değişkenleri:", strings.Join(unset, ", "))
		}
	}
	return nil
}
