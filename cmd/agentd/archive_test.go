package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/syhgorath/agatha/internal/daemon"
	"github.com/syhgorath/agatha/internal/store"
	"github.com/syhgorath/agatha/internal/web"
)

// Tarayıcının kullandığı adresler gerçek daemon'da: geçmiş, arşiv ve kalıcı
// silme. Silme, alt ajanın kırpılmamış loglarını da kaldırır.
func TestManageSessionsFromTheCockpit(t *testing.T) {
	d := startDesk(t, "http://127.0.0.1:1/v1")
	ctx, cancel := context.WithCancel(context.Background())
	st, err := store.Open(ctx, d.db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	for _, s := range []store.Session{{ID: "ana"}, {ID: "alt", ParentID: "ana"}, {ID: "kalan"}} {
		s.TraceID, s.WorkspacePath, s.Status = s.ID, d.ws, store.StatusCompleted
		if err := st.CreateSession(ctx, s); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dataPath("logs"), s.ID), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	ui, err := web.Listen("127.0.0.1:0", d.socket)
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- ui.Serve(ctx) }()
	t.Cleanup(func() { cancel(); <-served })
	base, key, _ := strings.Cut(ui.URL(), "#")
	do := func(method, path string, want int) daemon.Message {
		t.Helper()
		req, _ := http.NewRequest(method, base+"api/"+path, nil)
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var m daemon.Message
		if err := json.NewDecoder(resp.Body).Decode(&m); err != nil || resp.StatusCode != want {
			t.Fatalf("%s %s = %d %+v %v", method, path, resp.StatusCode, m, err)
		}
		return m
	}
	archive := func() int { t.Helper(); return len(do("GET", "sessions?archived=1", 200).Sessions) }

	if m := do("GET", "sessions/ana/history", 200); m.Type != daemon.TypeHistory || m.Workspace != d.ws {
		t.Errorf("history = %+v", m)
	}
	if m := do("GET", "sessions/ana/diff", 200); m.Type != daemon.TypeDiff || m.Note != daemon.DiffNoRepo {
		t.Errorf("diff = %+v", m)
	}
	do("POST", "sessions/ana/archive", 200)
	if archive() != 1 {
		t.Error("not archived")
	}
	do("POST", "sessions/ana/unarchive", 200)
	if archive() != 0 {
		t.Error("still archived")
	}
	do("DELETE", "sessions/ana", 200)
	do("DELETE", "sessions/ana", 404)
	logs, _ := os.ReadDir(dataPath("logs"))
	if len(logs) != 1 || logs[0].Name() != "kalan" {
		t.Errorf("logs left = %v", logs)
	}
	do("POST", "archive-finished", 200)
	if archive() != 1 || len(do("GET", "sessions", 200).Sessions) != 0 {
		t.Error("the finished session was not archived")
	}
}
