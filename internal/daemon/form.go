package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const (
	maxProjects = 6    // formda gösterilen son proje klasörü
	maxFolders  = 1000 // tek mesajda gönderilen alt klasör
)

// form, yeni görev formunu dolduran tek seferlik isteği yanıtlar.
func (s *Server) form(ctx context.Context, req Message) (Message, error) {
	m := Message{Type: req.Type}
	var err error
	switch req.Type {
	case TypeModels:
		if s.cfg.Models == nil {
			return m, errors.New("this daemon cannot list models")
		}
		m.Models, m.Model, err = s.cfg.Models(ctx)
	case TypeProjects:
		if s.cfg.Store != nil {
			m.Folders, err = s.cfg.Store.Workspaces(ctx)
		}
		// Silinmiş klasörde yeni görev başlatılamaz.
		m.Folders = slices.DeleteFunc(m.Folders, func(p string) bool {
			info, err := os.Stat(p)
			return err != nil || !info.IsDir()
		})
		m.Folders = m.Folders[:min(len(m.Folders), maxProjects)]
	case TypeFolders:
		m.Workspace, m.Folders, err = folders(req.Workspace)
		if len(m.Folders) > maxFolders {
			m.Folders, m.Cut = m.Folders[:maxFolders], true
		}
	}
	return m, err
}

// folders, dir'in gizli olmayan alt klasörlerinin adlarını döner; dir boşsa ev
// dizinine bakar. Alt klasörlerin içine bakılmaz: macOS, Belgeler ya da Masaüstü
// gibi klasörlere dokunulunca kullanıcıdan izin ister.
func folders(dir string) (abs string, names []string, err error) {
	if dir == "" {
		if dir, err = os.UserHomeDir(); err != nil {
			return "", nil, err
		}
	}
	if !filepath.IsAbs(dir) {
		return "", nil, errors.New("folder path must be absolute")
	}
	dir = filepath.Clean(dir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", nil, err
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		isDir := e.IsDir()
		if e.Type()&os.ModeSymlink != 0 {
			info, err := os.Stat(filepath.Join(dir, e.Name()))
			isDir = err == nil && info.IsDir()
		}
		if isDir {
			names = append(names, e.Name())
		}
	}
	return dir, names, nil
}
