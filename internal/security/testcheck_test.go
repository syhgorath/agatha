package security

import (
	"strings"
	"testing"
)

func TestNewTestCheck(t *testing.T) {
	cases := []struct {
		command, workdir string
		ok, masked       bool
		dir              string
	}{
		{"go test ./...", "", true, false, "."},
		{"go test ./... 2>&1", ".", true, false, "."},
		{"CGO_ENABLED=0 go test -run 'TestA' ./x", "", true, false, "."},
		{"cd calc && go test", "sub", true, false, "sub/calc"},
		{"go build ./... && go test ./...", "", true, false, "."},
		{"go test ./... | tail -5", "", true, true, "."},
		{"go test ./... || true", "", true, true, "."},
		{"go test ./...; echo done", "", true, true, "."},
		{"npm run test:unit", "web", true, false, "web"},
		{"python3 -m pytest tests", "", true, false, "."},
		{"go build ./...", "", false, false, ""},
		{"go vet ./...", "", false, false, ""},
		{"grep -rn 'go test' docs", "", false, false, ""},
		{"echo go test", "", false, false, ""},
		{"", "", false, false, ""},
	}
	for _, c := range cases {
		got, ok := NewTestCheck(c.command, c.workdir)
		if ok != c.ok || got.Masked != c.masked || (ok && got.Dir != c.dir) {
			t.Errorf("NewTestCheck(%q, %q) = %+v, %v", c.command, c.workdir, got, ok)
		}
	}
}

func TestTestCheckCovers(t *testing.T) {
	cases := []struct {
		passed, passedDir, failed, failedDir string
		want                                 bool
	}{
		{"go test ./...", "", "go test ./...", "", true},
		{"go test ./...", "", "go test -v -count=1 ./calc", "", true},
		{"go test -race ./...", "", "go test ./...", "", true},
		{"go test ./...", "", "go test", "calc", true},
		{"go test ./calc", "", "go test ./...", "", false},
		{"go test", "", "go test ./...", "", false},
		{"go test -run TestA ./...", "", "go test ./...", "", false},
		{"go test ./...", "calc", "go test ./...", "", false},
		{"pytest", "", "pytest tests/x.py", "", true},
		{"pytest tests/x.py", "", "pytest", "", false},
		{"npm test", "", "go test ./...", "", false},
	}
	for _, c := range cases {
		p, ok1 := NewTestCheck(c.passed, c.passedDir)
		f, ok2 := NewTestCheck(c.failed, c.failedDir)
		if !ok1 || !ok2 {
			t.Fatalf("not test commands: %+v", c)
		}
		if got := p.Covers(f); got != c.want {
			t.Errorf("%q (%s) covers %q (%s) = %v, want %v", c.passed, c.passedDir, c.failed, c.failedDir, got, c.want)
		}
	}
}

func TestOnlyDocs(t *testing.T) {
	for files, want := range map[string]bool{
		"README.md": true, "docs/a.MD b.rst": true, "a.md main.go": false, "requirements.txt": false, "Makefile": false, "": false,
	} {
		if got := OnlyDocs(strings.Fields(files)...); got != want {
			t.Errorf("OnlyDocs(%q) = %v", files, got)
		}
	}
}
