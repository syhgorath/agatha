// Package proc, bir sürecin hâlâ aynı süreç olup olmadığını (PID yeniden
// kullanımına karşı) PID + başlangıç zamanı ile doğrular.
package proc

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// StartTime, pid'li sürecin başlangıç zamanını işletim sisteminin verdiği
// biçimde döner (ps -o lstart=). Süreç yoksa hata döner. Biçim yalnızca
// aynı makinede karşılaştırma için kullanılır.
func StartTime(pid int) (string, error) {
	if pid <= 0 {
		return "", fmt.Errorf("invalid pid %d", pid)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ps", "-o", "lstart=", "-p", strconv.Itoa(pid))
	cmd.Env = []string{"LC_ALL=C", "TZ=UTC"}
	out, err := cmd.Output()
	s := strings.Join(strings.Fields(string(out)), " ")
	if err != nil || s == "" {
		return "", fmt.Errorf("process %d not found", pid)
	}
	return s, nil
}

// Alive, pid'li sürecin çalıştığını ve başlangıç zamanının started ile aynı
// olduğunu (yani PID'nin başka bir sürece verilmediğini) söyler.
func Alive(pid int, started string) bool {
	if started == "" {
		return false
	}
	now, err := StartTime(pid)
	return err == nil && now == started
}
