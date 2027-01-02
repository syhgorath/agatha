package shell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/syhgorath/agatha/internal/events/types"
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
	// Changed doluysa bir iş başlayınca ve bitince çalışanların listesini
	// alır. Sıra bozulmasın diye kilit altında çağrılır; Jobs'u çağırmamalıdır.
	Changed func(running []types.Job)

	mu     sync.Mutex
	list   []*job
	closed bool
	warned map[string]bool // yanlış olduğu söylenen portlar
}

type job struct {
	*pty.Job
	id      int
	command string
	stopped string // doluysa bitmedi, durduruldu: modele söylenecek durum
	told    bool   // model işin artık çalışmadığını öğrendi
	remind  bool   // başarılı bir komutta öğrendi: ilk hatada yinelenir
	located bool   // model işin dinlediği adresi öğrendi
}

func (j *job) running() bool {
	select {
	case <-j.Done():
		return false
	default:
		return true
	}
}

// status, modele söylenecek durumu döner; bitmiş işi model böylece öğrenmiş
// olur. Çağıran js.mu'yu tutar.
func (j *job) status() string {
	if j.running() {
		return "running"
	}
	j.told = true
	if j.stopped != "" {
		return j.stopped
	}
	return "exited with code " + strconv.Itoa(j.ExitCode())
}

// address, çalışan işin dinlediği adresi modele söyler.
func (js *Jobs) address(j *job) string {
	addrs := j.Listening() // kilitsiz: dış komut çalıştırır
	if len(addrs) == 0 {
		return ""
	}
	js.mu.Lock()
	j.located = true
	js.mu.Unlock()
	return "listening on: " + strings.Join(addrs[:min(len(addrs), 5)], ", ") + "\n"
}

// opened, işlerin dinlediği adresi açıldıktan sonraki ilk komutta bir kez söyler.
func (js *Jobs) opened() string {
	js.mu.Lock()
	var waiting []*job
	for _, j := range js.list {
		if j.running() && !j.located {
			waiting = append(waiting, j)
		}
	}
	js.mu.Unlock()
	var b strings.Builder
	for _, j := range waiting {
		if a := js.address(j); a != "" {
			fmt.Fprintf(&b, "NOTE: background job %d (%s) is now %s", j.id, j.command, a)
		}
	}
	return b.String()
}

var localPort = regexp.MustCompile(`(http://)?(?:localhost|127\.0\.0\.1|0\.0\.0\.0|\[::1?\])(?::(\d+))?`)
var httpClient = regexp.MustCompile(`\b(curl|wget)\b`)

// wrongPort, model kendi sunucusunu ararken hiçbir işinin dinlemediği bir yerel
// porta istek gönderdiyse doğru adresi söyler. Gerçek denemede qwen3:8b ve 14b
// kodu okumadan 5000'i denedi; macOS'ta orada başka bir hizmet boş ama başarılı
// yanıt verdiği için yanıldıklarını anlamadılar. Adresi iş başlarken ya da
// başarılı sonucun altında söylemek yetmedi: isteği yinelemediler. Bu yüzden
// hata döner. Her port için bir kez: orada kullanıcının başka bir sunucusu olabilir.
func (js *Jobs) wrongPort(command string) error {
	used := localPort.FindAllStringSubmatch(command, -1)
	if len(used) == 0 || !httpClient.MatchString(command) {
		return nil
	}
	js.mu.Lock()
	running := slices.DeleteFunc(slices.Clone(js.list), func(j *job) bool { return !j.running() })
	js.mu.Unlock()
	var open []string
	var jobs strings.Builder
	for _, j := range running {
		if a := js.address(j); a != "" {
			open = append(open, a)
			fmt.Fprintf(&jobs, " Background job %d (%s) is %s.", j.id, j.command, strings.TrimSpace(a))
		}
	}
	if len(open) == 0 {
		return nil
	}
	for _, m := range used {
		port := m[2]
		if port == "" && m[1] != "" {
			port = "80"
		}
		if port != "" && !regexp.MustCompile(`:`+port+`\b`).MatchString(strings.Join(open, " ")) && js.warn(port) {
			return fmt.Errorf("WRONG_PORT: this request did not reach your server: none of your background jobs uses port %s.%s Send the request again to that address", port, jobs.String())
		}
	}
	return nil
}

// warn, port için ilk çağrıda true döner.
func (js *Jobs) warn(port string) bool {
	js.mu.Lock()
	defer js.mu.Unlock()
	if js.warned == nil {
		js.warned = map[string]bool{}
	}
	first := !js.warned[port]
	js.warned[port] = true
	return first
}

// news, modelin haberi olmadan duran işleri bir kez söyler. Gerçek denemede
// qwen3:8b, kullanıcının durdurduğu sunucuya ulaşamayınca onun hiç
// başlamadığını sandı; durumu kendiliğinden sormadı. Haber başarılı bir komutla
// geldiyse ilk başarısız komutta bir kez daha söylenir: hatanın nedeni odur.
func (js *Jobs) news(failed bool) string {
	js.mu.Lock()
	defer js.mu.Unlock()
	var b strings.Builder
	for _, j := range js.list {
		if j.running() || j.told && !(failed && j.remind) {
			continue
		}
		j.remind = !failed
		status := j.status()
		if j.stopped == "" {
			status += "; read its output with background_job"
		}
		fmt.Fprintf(&b, "NOTE: background job %d (%s) is no longer running: %s\n", j.id, j.command, status)
	}
	return b.String()
}

func (js *Jobs) start(ctx context.Context, command, dir string) (string, error) {
	j, err := js.launch(command, dir)
	if err != nil {
		return "", err
	}
	select {
	case <-j.Done():
		js.mu.Lock()
		stopped := j.stopped
		j.told = true // sonuç aşağıda söyleniyor
		js.mu.Unlock()
		if stopped != "" {
			return fmt.Sprintf("job: %d\nstatus: %s\n%s", j.id, stopped, j.Output()), nil
		}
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
	var out func(string, bool)
	if js.Output != nil {
		out = js.Output(j.id)
		out("$ "+command+"\n", false)
		opts.OnOutput = live(out)
	}
	end := func(code int) {
		js.mu.Lock()
		js.changed()
		text := "[bitti]"
		switch {
		case j.stopped != "":
			text = "[durduruldu]"
		case code > 0:
			text = fmt.Sprintf("[çıkış kodu %d]", code)
		}
		js.mu.Unlock()
		if out != nil {
			out("", true)
			out(text, true)
		}
	}
	p, err := pty.StartJob(opts, command, dir, end)
	if err != nil {
		return nil, err
	}
	j.Job = p
	js.list = append(js.list, j)
	js.changed()
	return j, nil
}

// changed, çalışan işleri Changed'a bildirir; çağıran js.mu'yu tutar.
func (js *Jobs) changed() {
	if js.Changed == nil {
		return
	}
	running := []types.Job{}
	for _, j := range js.list {
		if j.running() {
			running = append(running, types.Job{ID: j.id, Command: j.command})
		}
	}
	js.Changed(running)
}

// Stop, işi kullanıcı adına durdurur ve kapanmasını bekler. Bitmiş iş hata
// değildir: düğmeye basılırken kendiliğinden bitmiş olabilir. Böyle bir iş
// hiç yoksa false döner.
func (js *Jobs) Stop(id int) bool {
	j := js.stopping(strconv.Itoa(id), "stopped by the user; do not start it again unless the user asks")
	if j == nil {
		return false
	}
	j.Stop()
	return true
}

// stopping, id numaralı işi bulur; çalışıyorsa neden durduğunu kaydeder.
func (js *Jobs) stopping(id, status string) *job {
	js.mu.Lock()
	defer js.mu.Unlock()
	for _, j := range js.list {
		if strconv.Itoa(j.id) == id {
			if status != "" && j.stopped == "" && j.running() {
				j.stopped = status
			}
			return j
		}
	}
	return nil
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
	summary := func() string {
		js.mu.Lock()
		defer js.mu.Unlock()
		return js.summary()
	}
	status := ""
	if a.Action == "stop" {
		status = "stopped"
	}
	j := js.stopping(a.ID.String(), status)
	switch {
	case j == nil && a.ID == "" && a.Action != "stop":
		return summary(), nil
	case j == nil:
		return "", fmt.Errorf("NOT_FOUND: no background job %q\n%s", a.ID, summary())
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
	status = j.status()
	js.mu.Unlock()
	return fmt.Sprintf("job: %d\ncommand: %s\nstatus: %s\n%s%s", j.id, j.command, status, js.address(j), j.Output()), nil
}
