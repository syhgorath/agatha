package daemon_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/syhgorath/agatha/internal/daemon"
	"github.com/syhgorath/agatha/internal/store"
)

func TestFoldersListsOnlyVisibleFolders(t *testing.T) {
	e := startDaemon(t, slow)
	home, _ := os.UserHomeDir()
	for _, d := range []string{"b/iç", "çay evi", ".gizli"} {
		os.MkdirAll(filepath.Join(home, d), 0o755)
	}
	os.WriteFile(filepath.Join(home, "dosya"), nil, 0o644)
	os.Symlink(filepath.Join(home, "b"), filepath.Join(home, "kisayol"))
	os.Symlink(filepath.Join(home, "dosya"), filepath.Join(home, "dosya-kisayolu"))
	os.Symlink(filepath.Join(home, "yok"), filepath.Join(home, "kopuk"))

	for path, want := range map[string]string{"": "b|kisayol|çay evi", home + "/b/../b/": "iç", home + "/b/iç": ""} {
		m := ask(t, e, daemon.Message{Type: daemon.TypeFolders, Workspace: path})
		if m.Type != daemon.TypeFolders || strings.Join(m.Folders, "|") != want || m.Cut {
			t.Errorf("%q = %+v, want %q", path, m, want)
		}
		if path == "" && m.Workspace != home || path != "" && m.Workspace != filepath.Clean(path) {
			t.Errorf("%q resolved to %q", path, m.Workspace)
		}
	}
	for _, path := range []string{"b", "../", home + "/yok", home + "/dosya"} {
		if m := ask(t, e, daemon.Message{Type: daemon.TypeFolders, Workspace: path}); m.Type != daemon.TypeError {
			t.Errorf("%q = %+v", path, m)
		}
	}
	// Uzun liste tek mesaja sığacak kadar kesilir.
	for i := range 1001 {
		os.Mkdir(filepath.Join(home, "b", "iç", strings.Repeat("u", 200)+string(rune('a'+i%26))+strings.Repeat("x", i/26)), 0o755)
	}
	if m := ask(t, e, daemon.Message{Type: daemon.TypeFolders, Workspace: home + "/b/iç"}); len(m.Folders) != 1000 || !m.Cut {
		t.Errorf("long list = %d, cut = %v", len(m.Folders), m.Cut)
	}
}

func TestProjectsAreTheLatestExistingWorkspaces(t *testing.T) {
	e := startDaemon(t, slow)
	root := t.TempDir()
	at := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	use := func(id, parent, dir string) string {
		t.Helper()
		p := filepath.Join(root, dir)
		at = at.Add(time.Minute)
		if err := e.store.CreateSession(context.Background(), store.Session{ID: id, TraceID: id, ParentID: parent, WorkspacePath: p, ModelProfile: "m", CreatedAt: at}); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for i, d := range []string{"a", "b", "c", "d", "e", "f", "g", "dosya", "silinmiş", "a"} {
		p := use(string(rune('0'+i)), "", d)
		if d == "dosya" {
			os.WriteFile(p, nil, 0o644)
		} else if d != "silinmiş" {
			os.MkdirAll(p, 0o755)
		}
	}
	os.MkdirAll(use("alt", "0", "alt-ajan"), 0o755)
	e.store.SetSessionStatus(context.Background(), "6", store.StatusCompleted)
	if err := e.store.SetArchived(context.Background(), "6", true); err != nil { // arşivlemek projeyi unutturmaz
		t.Fatal(err)
	}
	m := ask(t, e, daemon.Message{Type: daemon.TypeProjects})
	var got []string
	for _, p := range m.Folders {
		got = append(got, filepath.Base(p))
	}
	if strings.Join(got, " ") != "a g f e d c" || !filepath.IsAbs(m.Folders[0]) {
		t.Errorf("projects = %v", m.Folders)
	}
}

func TestModelsWithoutASource(t *testing.T) {
	e := startDaemon(t, slow)
	if m := ask(t, e, daemon.Message{Type: daemon.TypeModels}); m.Type != daemon.TypeError {
		t.Errorf("models = %+v", m)
	}
}
