package proc

import (
	"context"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Listening, pgid'li süreç grubunun bağlantı beklediği TCP adreslerini döner
// (ör. "127.0.0.1:8080"). Bütün arayüzleri dinleyen "localhost:8080" yazılır:
// ulaşılacak adres odur. Bilgi amaçlıdır; lsof yoksa ya da yanıt vermezse boş döner.
func Listening(pgid int) []string {
	if pgid <= 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	// -a: koşulların hepsi; yoksa lsof makinedeki bütün dinleyenleri de sayar.
	out, _ := exec.CommandContext(ctx, "lsof", "-nPw", "-a", "-g", strconv.Itoa(pgid), "-iTCP", "-sTCP:LISTEN", "-Fn").Output()
	return listening(string(out))
}

func listening(out string) (addrs []string) {
	for _, l := range strings.Split(out, "\n") {
		a, ok := strings.CutPrefix(l, "n")
		if port, all := strings.CutPrefix(a, "*:"); all {
			a = "localhost:" + port
		}
		if ok && !slices.Contains(addrs, a) {
			addrs = append(addrs, a)
		}
	}
	return addrs
}
