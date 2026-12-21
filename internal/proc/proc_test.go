package proc

import (
	"os"
	"os/exec"
	"testing"
)

func TestAlive(t *testing.T) {
	self, err := StartTime(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if !Alive(os.Getpid(), self) {
		t.Fatal("self should be alive")
	}
	if Alive(os.Getpid(), "Mon Jan  1 00:00:00 1990") {
		t.Fatal("different start time must not count as the same process")
	}

	cmd := exec.Command("sleep", "0")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if Alive(cmd.Process.Pid, self) {
		t.Fatal("exited process reported alive")
	}
	if _, err := StartTime(-1); err == nil {
		t.Fatal("invalid pid")
	}
}
