//go:build darwin

package macos

import (
	"bytes"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/syhgorath/agatha/internal/daemon"
)

// Uygulama, daemon'ın gerçekten yazdığı listeyi okur: alan adları değişirse
// bildirimler sessizce kesilmesin.
func TestNotices(t *testing.T) {
	if _, err := exec.LookPath("swiftc"); err != nil {
		t.Skip("swiftc yok")
	}
	bin := filepath.Join(t.TempDir(), "notices")
	if out, err := exec.Command("swiftc", "-o", bin, "Notices.swift", "testdata/main.swift").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	s := func(id, status string, live, waiting bool) daemon.SessionSummary {
		return daemon.SessionSummary{ID: id, Title: "testleri düzelt", Status: status, Workspace: "/w/proje", Live: live, Waiting: waiting}
	}
	untitled := s("plan", "completed", false, false)
	untitled.Title = ""
	var in bytes.Buffer
	for _, list := range [][]daemon.SessionSummary{
		nil,
		{s("a", "active", true, false), s("b", "active", true, false), s("plan", "active", true, false), s("eski", "completed", false, false)},
		{s("a", "active", true, true), s("b", "active", true, false), s("plan", "active", true, false), s("yeni", "active", true, true)},
		{s("a", "active", true, true), s("b", "failed", false, false), untitled, s("yeni", "active", true, false)},
		{s("a", "active", true, false), s("b", "failed", false, false)}, // "yeni" silindi
		{s("a", "active", true, true), s("b", "failed", false, false)},
		{s("a", "completed", false, false), s("b", "active", true, false)}, // "b" sürdürüldü
		{s("b", "completed", false, false)},
	} {
		if err := json.NewEncoder(&in).Encode(daemon.Message{Type: daemon.TypeSessions, Sessions: list}); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(bin)
	cmd.Stdin = &in
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	want := `a|Onayını bekliyor|testleri düzelt / proje
yeni|Onayını bekliyor|testleri düzelt / proje
b|Yarıda kaldı|testleri düzelt / proje
plan|Bitti|proje
a|Onayını bekliyor|testleri düzelt / proje
a|Bitti|testleri düzelt / proje
b|Bitti|testleri düzelt / proje`
	if got := strings.TrimSpace(string(out)); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}
