package pty

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"

	"github.com/syhgorath/agatha/internal/proc"
)

const (
	jobTail  = 64 << 10 // bellekte tutulan son çıktı
	jobGrace = 2 * time.Second
	jobDrain = 500 * time.Millisecond
)

// Job, kabuk oturumundan ayrı, kendi süreç grubunda süren bir komuttur
// (ör. geliştirme sunucusu). Stop ya da komutun bitmesi bütün grubu kapatır.
type Job struct {
	cmd  *exec.Cmd
	ptmx *os.File
	done chan struct{}

	mu      sync.Mutex
	tail    []byte
	dropped bool
	code    int
	news    chan struct{} // yeni çıktıda kapanır ve yenilenir
}

// StartJob, command'ı dir dizininde başlatır ve beklemeden döner. Stdin
// boştur. opts.OnOutput çıktıyı canlı alır; end, iş bitince bir kez çağrılır.
func StartJob(opts Options, command, dir string, end func(code int)) (*Job, error) {
	shell := opts.Shell
	if shell == "" {
		shell = "/bin/bash"
	}
	env := opts.Env
	if env == nil {
		env = os.Environ()
	}
	cmd := exec.Command(shell, "--noprofile", "--norc", "-c", "{\n"+command+"\n} </dev/null")
	cmd.Dir = dir
	cmd.Env = append(append([]string(nil), env...), "TERM=dumb", "PAGER=cat", "GIT_PAGER=cat")
	// Terminale bağlı süreç çıktısını biriktirmeden yazar; ayrıca kendi
	// oturumunda başlar, yani grubu tek seferde kapatılabilir.
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 50, Cols: 250})
	if err != nil {
		return nil, fmt.Errorf("pty start: %w", err)
	}
	j := &Job{cmd: cmd, ptmx: ptmx, done: make(chan struct{}), news: make(chan struct{})}
	chunks, drained := make(chan []byte, 64), make(chan struct{})
	go readLoop(ptmx, chunks)
	go func() {
		defer close(drained)
		var pending []byte
		for c := range chunks {
			j.add(c)
			if opts.OnOutput != nil {
				pending = append(pending, c...)
				cut := safeCut(pending, len(pending))
				opts.OnOutput(string(clean(pending[:cut])))
				pending = append([]byte(nil), pending[cut:]...)
			}
		}
		if opts.OnOutput != nil && len(pending) > 0 {
			opts.OnOutput(string(clean(pending)))
		}
	}()
	go j.wait(drained, end)
	return j, nil
}

func (j *Job) add(p []byte) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.tail = append(j.tail, p...)
	if over := len(j.tail) - jobTail; over > 0 {
		j.tail, j.dropped = append([]byte(nil), j.tail[over:]...), true
	}
	close(j.news)
	j.news = make(chan struct{})
}

// wait, komut bitince geride kalan alt süreçleri de kapatır: yoksa işi bitmiş
// görünen bir sunucu kullanıcının makinesinde çalışmayı sürdürürdü.
func (j *Job) wait(drained <-chan struct{}, end func(int)) {
	code := -1
	if err := j.cmd.Wait(); err == nil {
		code = 0
	} else if ee := (*exec.ExitError)(nil); errors.As(err, &ee) {
		code = ee.ExitCode()
	}
	// Çıktısını başka yere yönlendirmiş bir alt süreç terminali tutmaz; bu
	// yüzden terminalin kapanmasına değil grubun boşalmasına bakılır.
	alive := j.signal(syscall.SIGTERM) == nil
	for end := time.Now().Add(jobDrain); alive && time.Now().Before(end); alive = j.signal(0) == nil {
		time.Sleep(10 * time.Millisecond)
	}
	if alive {
		_ = j.signal(syscall.SIGKILL)
	}
	select {
	case <-drained:
	case <-time.After(jobDrain): // gruptan ayrılmış bir süreç terminali tutuyor
	}
	_ = j.ptmx.Close()
	<-drained
	j.mu.Lock()
	j.code = code
	j.mu.Unlock()
	close(j.done)
	if end != nil {
		end(code)
	}
}

func (j *Job) signal(sig syscall.Signal) error { return syscall.Kill(-j.cmd.Process.Pid, sig) }

// Listening, çalışan işin bağlantı beklediği adresleri döner.
func (j *Job) Listening() []string {
	select {
	case <-j.done: // süreç numarası artık başkasının olabilir
		return nil
	default:
		return proc.Listening(j.cmd.Process.Pid)
	}
}

// Done, iş bitince kapanan kanaldır.
func (j *Job) Done() <-chan struct{} { return j.done }

// News, bundan sonraki ilk çıktıda kapanan kanaldır.
func (j *Job) News() <-chan struct{} {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.news
}

// Output, son çıktıyı döner.
func (j *Job) Output() string {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := string(clean(j.tail))
	if j.dropped { // baştaki yarım satır atılır
		_, out, _ = strings.Cut(out, "\n")
		out = "…\n" + out
	}
	return out
}

// ExitCode, biten işin çıkış kodudur; sinyalle kapandıysa -1.
func (j *Job) ExitCode() int {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.code
}

// Stop, işi bütün alt süreçleriyle kapatır ve bitmesini bekler.
func (j *Job) Stop() {
	select {
	case <-j.done:
		return
	default:
	}
	_ = j.signal(syscall.SIGTERM)
	select {
	case <-j.done:
	case <-time.After(jobGrace):
		_ = j.signal(syscall.SIGKILL)
		<-j.done
	}
}
