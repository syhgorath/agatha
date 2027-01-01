package daemon

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/syhgorath/agatha/internal/git"
)

func TestBigDiffsFitInAMessage(t *testing.T) {
	line := "+" + strings.Repeat("<", 99) + "\n" // JSON'da 6 kat büyür
	files := []git.FileDiff{
		{Path: "dev", Patch: strings.Repeat(line, 5000), Added: 5000},
		{Path: "orta", Patch: strings.Repeat(line, 600), Added: 600},
		{Path: "küçük", Patch: "+a", Added: 1},
	}
	out := fitFiles(files, 450_000)
	b, _ := json.Marshal(out)
	if len(b) > 450_010 || len(out) != 3 {
		t.Fatalf("%d bytes, %d files", len(b), len(out))
	}
	if f := out[0]; !f.Cut || len(f.Patch) == 0 || len(f.Patch) > maxFilePatch || !strings.HasSuffix(f.Patch, "<") || (len(f.Patch)+1)%len(line) != 0 {
		t.Errorf("the long patch was not cut at a line end: %d bytes, cut=%v", len(f.Patch), f.Cut)
	}
	if f := out[1]; !f.Cut || f.Patch != "" || f.Added != 600 {
		t.Errorf("the patch that does not fit = %d bytes, cut=%v", len(f.Patch), f.Cut)
	}
	if out[2] != files[2] {
		t.Errorf("a small file was lost behind big ones: %+v", out[2])
	}
	if out := fitFiles(files, 150); len(out) != 2 {
		t.Errorf("%d names fit in 150 bytes", len(out))
	}
}
