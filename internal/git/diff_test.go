package git

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestChangesBetweenCheckpoints(t *testing.T) {
	repo := newRepo(t)
	// Kullanıcının git ayarı ayrıştırmayı bozmamalı.
	sh(t, repo, "config", "diff.noprefix", "true")
	sh(t, repo, "config", "diff.external", "false")
	sub := filepath.Join(repo, "alt dizin")
	write(t, filepath.Join(sub, "ölçü notu.txt"), "bir\niki\n")
	write(t, filepath.Join(sub, "silinecek.txt"), "x\n")
	write(t, filepath.Join(sub, "tırnak\".txt"), "eski\n")
	ctx := context.Background()
	c, err := New(ctx, sub, "s")
	if err != nil {
		t.Fatal(err)
	}
	from, err := c.Create(ctx, "step 1")
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(sub, "ölçü notu.txt"), "bir\ndiff --git a/x b/x\n++ üç\n")
	write(t, filepath.Join(sub, "tırnak\".txt"), "yeni\n")
	write(t, filepath.Join(sub, "boş.txt"), "")
	write(t, filepath.Join(sub, "a", "iç.txt"), "")
	write(t, filepath.Join(sub, "resim.bin"), "\x00\x01")
	os.Remove(filepath.Join(sub, "silinecek.txt"))
	write(t, filepath.Join(repo, "a.txt"), "workspace dışında\n")
	to, err := c.Create(ctx, "session end")
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(sub, "sonradan.txt"), "kullanıcı yazdı\n")

	// Onay kartı farkı olduğu gibi gösterir; dosya adı orada da okunmalı.
	if text, err := c.diffText(ctx, from, to); err != nil || !strings.Contains(text, "b/ölçü notu.txt") {
		t.Errorf("raw diff = %q, %v", text, err)
	}

	got := map[string]FileDiff{}
	files, err := c.Changes(ctx, from, to)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		got[f.Path] = f
	}
	patch := got["ölçü notu.txt"].Patch
	if !strings.HasPrefix(patch, "@@") || !strings.HasSuffix(patch, "-iki\n+diff --git a/x b/x\n+++ üç") {
		t.Errorf("patch = %q", patch)
	}
	for path, want := range map[string]FileDiff{
		"ölçü notu.txt": {Status: FileModified, Added: 2, Deleted: 1},
		"silinecek.txt": {Status: FileDeleted, Deleted: 1},
		"tırnak\".txt":  {Status: FileModified, Added: 1, Deleted: 1},
		"boş.txt":       {Status: FileAdded},
		"a/iç.txt":      {Status: FileAdded}, // klasör adı git'in a/ ön ekiyle karışmaz
		"resim.bin":     {Status: FileAdded, Binary: true},
	} {
		f, ok := got[path]
		f.Path, f.Patch = "", ""
		if !ok || f != want {
			t.Errorf("%s = %+v (%v), want %+v", path, f, ok, want)
		}
	}
	if len(files) != 6 {
		t.Errorf("%d files: %+v", len(files), files)
	}

	if now, err := c.Changes(ctx, from, ""); err != nil || len(now) != 7 {
		t.Errorf("against the current state = %d files, %v", len(now), err)
	}
	if same, err := c.Changes(ctx, to, to); err != nil || len(same) != 0 {
		t.Errorf("no change = %+v, %v", same, err)
	}
	sh(t, repo, "update-ref", "-d", from)
	if _, err := c.Changes(ctx, from, to); !errors.Is(err, ErrNoCheckpoint) {
		t.Errorf("pruned checkpoint = %v", err)
	}
	if _, err := c.Changes(ctx, "HEAD", to); err == nil || errors.Is(err, ErrNoCheckpoint) {
		t.Errorf("a foreign ref was accepted: %v", err)
	}
}
