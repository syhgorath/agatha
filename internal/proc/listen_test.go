package proc

import (
	"net"
	"os/exec"
	"slices"
	"syscall"
	"testing"
)

func TestListeningParsesLsof(t *testing.T) {
	got := listening("p12\nf3\nn127.0.0.1:18080\nf4\nn*:3000\nf5\nn*:3000\nf6\nn[::1]:3001\n")
	if want := []string{"127.0.0.1:18080", "localhost:3000", "[::1]:3001"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := listening(""); got != nil {
		t.Errorf("empty = %q", got)
	}
}

// Yalnızca istenen grubun adresleri döner, makinedeki öbür dinleyenler değil.
func TestListeningIsLimitedToTheGroup(t *testing.T) {
	if _, err := exec.LookPath("lsof"); err != nil {
		t.Skip("lsof yok")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if got := Listening(syscall.Getpgrp()); !slices.Contains(got, l.Addr().String()) {
		t.Errorf("own group = %q, want %s", got, l.Addr())
	}
	other := exec.Command("sleep", "30")
	other.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { other.Process.Kill(); other.Wait() }()
	if got := Listening(other.Process.Pid); len(got) != 0 {
		t.Errorf("other group = %q", got)
	}
}
