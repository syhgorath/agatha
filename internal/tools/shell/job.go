package shell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/pty"
	"github.com/syhgorath/agatha/internal/security"
)

const (
	maxJobs    = 4 // aynı anda çalışan
	maxJobWait = 60
)

// jobStart, yeni işin hemen düşüp düşmediğini görmek için beklenen süredir.
var jobStart = 2 * time.Second

// Jobs, oturumun arka plan işleridir ve background_job aracıdır. İşler
// bash_exec'in "background" seçeneğiyle, aynı izin ve onaydan geçerek başlar;
// bu araç yalnızca onları okur ve durdurur, bu yüzden onay istemez.
type Jobs struct {
	// Output doluysa id numaralı işin canlı çıktısının alıcısını döner.
	Output func(id int) func(text string, done bool)

	mu     sync.Mutex
	list   []*job
	closed bool
}

type job struct {
	*pty.Job
	id      int
	command string
	stopped bool
}

func (j *job) running() bool {
	select {
	case <-j.Done():
		return false
	default:
		return true
	}
}

func (j *job) status() string {
	switch {
	case j.running():
		return "running"
	case j.stopped:
		return "stopped"
	}
	return "exited with code " + strconv.Itoa(j.ExitCode())
}

func (js *Jobs) start(ctx context.Context, command, dir string) (string, error) {
	j, err := js.launch(command, dir)
	if err != nil {
		return "", err
	}
	select {
	case <-j.Done():
		out := fmt.Sprintf("exit_code: %d\n(the command finished immediately; nothing is running in the background)\n%s", j.ExitCode(), j.Output())
		if j.ExitCode() != 0 {
			return out, fmt.Errorf("command exited with code %d", j.ExitCode())
		}
		return out, nil
	case <-ctx.Done():
		j.Stop()
		return "", ctx.Err()
	case <-time.After(jobStart):
	}
	return fmt.Sprintf("job: %d\nstatus: running\n(Read its output or stop it with background_job. It is stopped automatically when this session ends, so do not tell the user that it keeps running.)\n%s", j.id, j.Output()), nil
}

func (js *Jobs) launch(command, dir string) (*job, error) {
	js.mu.Lock()
	defer js.mu.Unlock()
	if js.closed {
		return nil, pty.ErrClosed
	}
	running := 0
	for _, j := range js.list {
		if j.running() {
			running++
		}
	}
	if running >= maxJobs {
		return nil, fmt.Errorf("TOO_MANY_JOBS: %d background jobs are already running; stop one with background_job first\n%s", running, js.summary())
	}
	j := &job{id: len(js.list) + 1, command: command}
	opts := pty.Options{Env: guardGit(scrubEnv(os.Environ()))}
	var end func(int)
	if js.Output != nil {
		out := js.Output(j.id)
		out("$ "+command+"\n", false)
		opts.OnOutput = live(out)
		end = func(code int) {
			out("", true)
			text := "[bitti]"
			if code > 0 {
				text = fmt.Sprintf("[çıkış kodu %d]", code)
			}
			out(text, true)
		}
	}
	p, err := pty.StartJob(opts, command, dir, end)
	if err != nil {
		return nil, err
	}
	j.Job = p
	js.list = append(js.list, j)
	return j, nil
}

// summary, işleri listeler; çağıran js.mu'yu tutar.
func (js *Jobs) summary() string {
	if len(js.list) == 0 {
		return "No background job was started. Start one with bash_exec and background: true."
	}
	var b strings.Builder
	for _, j := range js.list {
		fmt.Fprintf(&b, "job %d: %s, %s\n", j.id, j.status(), j.command)
	}
	return b.String()
}

// Close, çalışan bütün işleri durdurur.
func (js *Jobs) Close() error {
	js.mu.Lock()
	js.closed = true
	list := js.list
	js.mu.Unlock()
	var wg sync.WaitGroup
	for _, j := range list {
		wg.Go(j.Stop)
	}
	wg.Wait()
	return nil
}

type jobArgs struct {
	ID      json.Number `json:"id"` // modeller bazen metin olarak gönderir
	Action  string      `json:"action"`
	WaitSec int         `json:"wait_sec"`
}

func (js *Jobs) Definition() llm.ToolDef {
	return llm.ToolDef{
		Type: "function",
		Function: llm.FunctionDef{
			Name:        "background_job",
			Description: "Read the recent output and status of a background job started by bash_exec with background: true, or stop it. Leave id out to list the jobs.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":       map[string]any{"type": "integer", "description": "Job number returned by bash_exec"},
					"action":   map[string]any{"type": "string", "enum": []string{"output", "stop"}, "description": "Default: output"},
					"wait_sec": map[string]any{"type": "integer", "description": fmt.Sprintf("output: wait up to this many seconds (max %d) for new output or for the job to end", maxJobWait)},
				},
			},
		},
	}
}

func (js *Jobs) parse(argsJSON string) (jobArgs, error) {
	var a jobArgs
	if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
		return a, fmt.Errorf("INVALID_ARGS: %w", err)
	}
	if a.Action != "" && a.Action != "output" && a.Action != "stop" {
		return a, errors.New(`INVALID_ARGS: action must be "output" or "stop"`)
	}
	if a.WaitSec < 0 || a.WaitSec > maxJobWait {
		return a, fmt.Errorf("INVALID_ARGS: wait_sec must be between 0 and %d", maxJobWait)
	}
	return a, nil
}

func (js *Jobs) Assess(argsJSON string) security.Assessment {
	a, err := js.parse(argsJSON)
	return security.Assessment{Decision: security.PolicyAllowed, Risk: security.RiskLow,
		Summary: strings.TrimSpace("background_job " + a.ID.String() + " " + a.Action), Err: err}
}

func (js *Jobs) Execute(ctx context.Context, argsJSON string) (string, error) {
	a, err := js.parse(argsJSON)
	if err != nil {
		return "", err
	}
	js.mu.Lock()
	var j *job
	for _, o := range js.list {
		if strconv.Itoa(o.id) == a.ID.String() {
			j = o
		}
	}
	summary := js.summary()
	if j != nil && a.Action == "stop" && j.running() {
		j.stopped = true
	}
	js.mu.Unlock()
	switch {
	case j == nil && a.ID == "" && a.Action != "stop":
		return summary, nil
	case j == nil:
		return "", fmt.Errorf("NOT_FOUND: no background job %q\n%s", a.ID, summary)
	case a.Action == "stop":
		j.Stop()
	case a.WaitSec > 0:
		select {
		case <-j.News():
		case <-j.Done():
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(time.Duration(a.WaitSec) * time.Second):
		}
	}
	js.mu.Lock()
	status := j.status()
	js.mu.Unlock()
	return fmt.Sprintf("job: %d\ncommand: %s\nstatus: %s\n%s", j.id, j.command, status, j.Output()), nil
}
