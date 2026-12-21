package security

import "testing"

func TestCommandScopeCovers(t *testing.T) {
	cases := []struct {
		allowed, cmd string
		want         bool
	}{
		{"go test ./...", "go test ./...", true},
		{"go test ./...", "go test ./internal/...", true},
		{"go test ./...", "go test ./internal/engine", true},
		{"go test ./...", "go test", true},
		{"go test ./...", "/usr/local/go/bin/go test ./...", true},
		{"go test ./...", "go test -v ./...", false},         // yeni bayrak
		{"go test ./...", "go test ./../other/...", false},   // yukarı çıkış
		{"go test ./...", "go build ./...", false},           // farklı alt komut
		{"go test ./...", "go test ./... ; rm -rf ~", false}, // metakarakter
		{"go test ./internal/...", "go test ./...", false},   // daha geniş
		{"go test -run TestX ./...", "go test -run TestX ./pkg", true},
		{"make", "make", true},
		{"make test", "make lint", false},
		{"rm a.txt", "rm b.txt", false},
		{"rm a.txt", "rm -rf a.txt", false},
		{"npm install", "npm install left-pad", false},
	}
	for _, c := range cases {
		s, ok := NewCommandScope(c.allowed)
		if !ok {
			t.Fatalf("scope(%q) not ok", c.allowed)
		}
		o, ok := NewCommandScope(c.cmd)
		got := ok && s.Covers(o)
		if got != c.want {
			t.Errorf("%q covers %q = %v, want %v", c.allowed, c.cmd, got, c.want)
		}
	}
	for _, cmd := range []string{"", "  ", "a | b", "echo $HOME", "x > y"} {
		if _, ok := NewCommandScope(cmd); ok {
			t.Errorf("NewCommandScope(%q) should fail", cmd)
		}
	}
}
