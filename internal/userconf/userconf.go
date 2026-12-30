// Package userconf, kullanıcının ~/.agentd altındaki JSON yapılandırmalarını
// (mcp.json, nodes.json) okur.
//
// Güvenlik: bu dosyalar agentd'nin çalıştıracağı programları ve bağlanacağı
// makineleri belirler. Bu yüzden yalnızca kullanıcının kendi dosyasından
// okunurlar, workspace içindeki bir dosyadan asla: depo içeriği güvenilmezdir.
package userconf

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrInsecure, dosyayı başkaları değiştirebildiğinde döner.
var ErrInsecure = errors.New("insecure config file")

// Load, path'teki JSON'u v'ye okur; bilinmeyen alan hatadır. Dosya yoksa
// (false, nil) döner.
func Load(path string, v any) (bool, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if info.Mode().Perm()&0o022 != 0 {
		return false, fmt.Errorf("%w: %s is writable by group or others (mode %v); run: chmod 600 %s",
			ErrInsecure, path, info.Mode().Perm(), path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return false, fmt.Errorf("%s: %w", path, err)
	}
	return true, nil
}

// InWorkspace, root'un listedeki dizinlerden birinde (ya da altında) olup
// olmadığını söyler. Boş liste her dizini kapsar.
func InWorkspace(workspaces []string, root string) bool {
	if len(workspaces) == 0 {
		return true
	}
	root = canonical(root)
	for _, w := range workspaces {
		w = canonical(expandHome(w))
		if root == w || strings.HasPrefix(root, w+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}

// canonical, yolu mutlak ve sembolik linkleri çözülmüş hale getirir; çözülemezse
// temizlenmiş mutlak yolu döner.
func canonical(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	return filepath.Clean(p)
}
