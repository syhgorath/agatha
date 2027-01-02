package shell

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/syhgorath/agatha/internal/events/types"
	"github.com/syhgorath/agatha/internal/security"
)

func jobTool(t *testing.T) *BashTool {
	t.Helper()
	old := jobStart
	jobStart = 300 * time.Millisecond
	b := New(t.TempDir())
	b.Jobs = &Jobs{}
	t.Cleanup(func() { b.Jobs.Close(); b.Close(); jobStart = old })
	return b
}

func read(t *testing.T, js *Jobs, args string) string {
	t.Helper()
	out, err := js.Execute(context.Background(), args)
	if err != nil {
		t.Fatalf("%s: %v\n%s", args, err, out)
	}
	return out
}

// gone, sürecin kapandığını bekleyerek doğrular.
func gone(pid int) bool {
	for range 100 {
		if syscall.Kill(pid, 0) != nil {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

var childPID = regexp.MustCompile(`child=(\d+)`)

func child(t *testing.T, out string) int {
	t.Helper()
	m := childPID.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no child pid in %q", out)
	}
	pid, _ := strconv.Atoi(m[1])
	return pid
}

const serverLike = `sleep 60 & echo child=$!; wait`

func TestBackgroundJobRunsWhileOthersWork(t *testing.T) {
	b := jobTool(t)
	start := time.Now()
	out, err := b.Execute(context.Background(), args(`echo hazır; while [ ! -f dur ]; do sleep 0.05; done; echo gördüm; sleep 60`, "background", true))
	if err != nil || !strings.Contains(out, "job: 1\nstatus: running") || !strings.Contains(out, "hazır") || time.Since(start) > 10*time.Second {
		t.Fatalf("start = %q %v", out, err)
	}
	// İş sürerken sıradan komutlar çalışır.
	if out, err := b.Execute(context.Background(), args("touch dur")); err != nil {
		t.Fatalf("foreground = %q %v", out, err)
	}
	for deadline := time.Now().Add(10 * time.Second); ; {
		out = read(t, b.Jobs, `{"id":"1","wait_sec":5}`)
		if strings.Contains(out, "gördüm") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("output = %q", out)
		}
	}
	if out := read(t, b.Jobs, `{}`); !strings.Contains(out, "job 1: running") {
		t.Errorf("list = %q", out)
	}
	if out := read(t, b.Jobs, `{"id":1,"action":"stop"}`); !strings.Contains(out, "status: stopped") {
		t.Errorf("stop = %q", out)
	}
	if _, err := b.Jobs.Execute(context.Background(), `{"id":7}`); err == nil || !strings.Contains(err.Error(), "job 1: stopped") {
		t.Errorf("unknown id = %v", err)
	}
}

// Hemen düşen komut çalışıyor gibi gösterilmez.
func TestBackgroundJobThatFailsAtOnce(t *testing.T) {
	b := jobTool(t)
	out, err := b.Execute(context.Background(), args("echo kapı dolu; exit 3", "background", true))
	if err == nil || !strings.Contains(err.Error(), "code 3") || !strings.Contains(out, "kapı dolu") || strings.Contains(out, "status: running") || strings.Contains(out, "NOTE") {
		t.Errorf("out=%q err=%v", out, err)
	}
	if out := read(t, b.Jobs, `{"id":1}`); !strings.Contains(out, "exited with code 3") {
		t.Errorf("status = %q", out)
	}
}

// Durdurulan, oturumla kapanan ya da kendi biten iş geride süreç bırakmaz.
func TestBackgroundJobsLeaveNoProcess(t *testing.T) {
	b := jobTool(t)
	for name, c := range map[string]struct {
		command string
		end     func()
	}{
		"stop":           {serverLike, func() { read(t, b.Jobs, `{"id":1,"action":"stop"}`) }},
		"ignores TERM":   {`trap "" TERM; ` + serverLike, func() { read(t, b.Jobs, `{"id":1,"action":"stop"}`) }},
		"leader is done": {`sleep 60 & echo child=$!`, func() {}},
		"quiet child":    {`(trap "" TERM HUP; exec sleep 60) >/dev/null 2>&1 & echo child=$!; sleep 0.2`, func() {}},
		"session ends":   {serverLike, func() { b.Jobs.Close() }},
	} {
		b.Jobs = &Jobs{}
		out, err := b.Execute(context.Background(), args(c.command, "background", true))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		pid := child(t, out)
		c.end()
		if !gone(pid) {
			syscall.Kill(pid, syscall.SIGKILL)
			t.Errorf("%s: child %d is still running", name, pid)
		}
	}
}

func TestBackgroundJobCancelledWhileStarting(t *testing.T) {
	b := jobTool(t)
	jobStart = 10 * time.Second
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	if _, err := b.Execute(ctx, args(serverLike, "background", true)); err != context.Canceled {
		t.Fatalf("err = %v", err)
	}
	if out := read(t, b.Jobs, `{}`); strings.Contains(out, "running") {
		t.Errorf("list = %q", out)
	}
}

func TestBackgroundJobLimit(t *testing.T) {
	b := jobTool(t)
	jobStart = 10 * time.Millisecond
	for range maxJobs {
		if _, err := b.Execute(context.Background(), args("sleep 60", "background", true)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := b.Execute(context.Background(), args("sleep 60", "background", true)); err == nil || !strings.Contains(err.Error(), "TOO_MANY_JOBS") {
		t.Errorf("err = %v", err)
	}
	read(t, b.Jobs, `{"id":2,"action":"stop"}`)
	if _, err := b.Execute(context.Background(), args("sleep 60", "background", true)); err != nil {
		t.Errorf("after a stop: %v", err)
	}
	b.Jobs.Close()
	if _, err := b.Execute(context.Background(), args("sleep 60", "background", true)); err == nil {
		t.Error("a job started after the session was closed")
	}
}

// Arka plan, izin kurallarını gevşetmez.
func TestBackgroundKeepsThePolicy(t *testing.T) {
	b := jobTool(t)
	if as := b.Assess(args("go test ./...", "background", true)); as.Decision != security.PolicyRequiresApproval || as.Check != nil || !strings.Contains(as.Summary, "(arka planda)") {
		t.Errorf("assess = %+v", as)
	}
	edited, err := b.Assess(args("npm run dev", "background", true)).Edit("npm run start")
	if err != nil || !strings.Contains(edited, `"background":true`) {
		t.Errorf("edited = %s %v", edited, err)
	}
	if _, err := b.Execute(context.Background(), args("sudo true", "background", true)); err == nil || !strings.Contains(err.Error(), "PERMISSION_DENIED") {
		t.Errorf("blocked command: %v", err)
	}
	t.Setenv("DENEME_API_KEY", "gizli")
	if out, err := b.Execute(context.Background(), args(`pwd; echo "anahtar=[$DENEME_API_KEY]"`, "background", true)); err != nil || !strings.Contains(out, "anahtar=[]") || !strings.Contains(out, filepath.Base(b.Root)) {
		t.Errorf("env = %q %v", out, err)
	}
	// Arka planı olmayan araç (alt ajan, uzak makine) bunu ne önerir ne kabul eder.
	plain := New(b.Root)
	if as := plain.Assess(args("sleep 1", "background", true)); as.Err == nil {
		t.Error("background accepted without Jobs")
	}
	if p := plain.Definition().Function.Parameters.(map[string]any)["properties"].(map[string]any); p["background"] != nil {
		t.Error("background offered without Jobs")
	}
}

func TestBackgroundOutputIsLiveAndBounded(t *testing.T) {
	b := jobTool(t)
	var mu sync.Mutex
	var live strings.Builder
	b.Jobs.Output = func(id int) func(string, bool) {
		return func(text string, done bool) {
			mu.Lock()
			defer mu.Unlock()
			live.WriteString(text)
		}
	}
	script := filepath.Join(b.Root, "x.sh")
	os.WriteFile(script, []byte("i=0; while [ $i -lt 20000 ]; do echo satır $i; i=$((i+1)); done; printf '\\033[31mson\\033[0m\\n'"), 0o600)
	jobStart = 20 * time.Second
	out, err := b.Execute(context.Background(), args("bash x.sh", "background", true))
	if err != nil || len(out) > 80<<10 || !strings.Contains(out, "satır 19999\nson\n") || strings.Contains(out, "satır 0\n") {
		t.Fatalf("len=%d err=%v end=%q", len(out), err, out[max(0, len(out)-60):])
	}
	<-b.Jobs.list[0].Done()
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if s := live.String(); !strings.Contains(s, "satır 0\n") || !strings.HasSuffix(s, "son\n[bitti]") {
		t.Errorf("live end = %q", s[max(0, len(s)-60):])
	}
}

func TestTimeoutSuggestsBackground(t *testing.T) {
	b := jobTool(t)
	out, err := b.Execute(context.Background(), args("sleep 20", "timeout_sec", 1))
	if err == nil || !strings.Contains(out, "background: true") {
		t.Errorf("out=%q err=%v", out, err)
	}
}

// Girdi bekleyen komut askıda kalmaz.
func TestBackgroundJobHasNoInput(t *testing.T) {
	b := jobTool(t)
	jobStart = 10 * time.Second
	if out, err := b.Execute(context.Background(), args("cat; echo bitti", "background", true)); err != nil || !strings.Contains(out, "finished immediately") {
		t.Errorf("out=%q err=%v", out, err)
	}
}

// Kokpit çalışan işleri görür ve durdurur; model de işi kimin durdurduğunu öğrenir.
func TestUserSeesAndStopsJobs(t *testing.T) {
	b := jobTool(t)
	lists := make(chan []types.Job, 20)
	b.Jobs.Changed = func(running []types.Job) { lists <- running }
	lines := make(chan string, 20)
	b.Jobs.Output = func(int) func(string, bool) { return func(text string, _ bool) { lines <- text } }
	next := func(want string) {
		t.Helper()
		select {
		case l := <-lists:
			var ids []string
			for _, j := range l {
				ids = append(ids, strconv.Itoa(j.ID)+" "+j.Command)
			}
			if got := strings.Join(ids, ", "); got != want || l == nil {
				t.Fatalf("running = %q (nil %v), want %q", got, l == nil, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no change; want %q", want)
		}
	}
	for _, c := range []string{"sleep 60", "sleep 61"} {
		if _, err := b.Execute(context.Background(), args(c, "background", true)); err != nil {
			t.Fatal(err)
		}
	}
	next("1 sleep 60")
	next("1 sleep 60, 2 sleep 61")
	if !b.Jobs.Stop(1) {
		t.Fatal("job 1 was not found")
	}
	next("2 sleep 61")
	for l := ""; l != "[durduruldu]"; {
		select {
		case l = <-lines:
		case <-time.After(5 * time.Second):
			t.Fatal("the output does not say that the job was stopped")
		}
	}
	if out := read(t, b.Jobs, `{"id":1}`); !strings.Contains(out, "status: stopped by the user") {
		t.Errorf("model sees %q", out)
	}
	if b.Jobs.Stop(3) || b.Jobs.Stop(0) {
		t.Error("unknown job reported as stopped")
	}
	// Kendiliğinden biten iş listeden düşer; geç kalan düğme onu "durduruldu" yapmaz.
	if _, err := b.Execute(context.Background(), args("exit 3", "background", true)); err == nil {
		t.Error("failed job reported as success")
	}
	next("2 sleep 61, 3 exit 3")
	next("2 sleep 61")
	if !b.Jobs.Stop(3) || !strings.Contains(read(t, b.Jobs, `{"id":3}`), "exited with code 3") {
		t.Errorf("finished job = %q", read(t, b.Jobs, `{"id":3}`))
	}
}

// İş daha başlangıç beklemesindeyken durdurulursa modele hata olarak görünmez.
func TestStopWhileTheJobIsStarting(t *testing.T) {
	b := jobTool(t)
	jobStart = 20 * time.Second
	b.Jobs.Changed = func(running []types.Job) {
		if len(running) == 1 {
			go b.Jobs.Stop(1)
		}
	}
	out, err := b.Execute(context.Background(), args("sleep 60", "background", true))
	if err != nil || !strings.Contains(out, "status: stopped by the user") {
		t.Errorf("start = %q %v", out, err)
	}
}

// Durdurulan ya da çöken işi model sormadan, sonraki komutun sonucunda ve bir
// kez öğrenir; kendi durdurduğu iş ona haber verilmez.
func TestModelIsToldThatAJobEnded(t *testing.T) {
	b := jobTool(t)
	run := func(command string, kv ...any) string {
		t.Helper()
		out, err := b.Execute(context.Background(), args(command, kv...))
		if err != nil {
			t.Fatalf("%s: %q %v", command, out, err)
		}
		return out
	}
	for _, c := range []string{"sleep 60", "while [ ! -f dur ]; do sleep 0.05; done; exit 3", "sleep 62"} {
		if out := run(c, "background", true); !strings.Contains(out, "status: running") || strings.Contains(out, "NOTE") {
			t.Fatalf("start = %q", out)
		}
	}
	if out := run("printf tamam"); strings.Contains(out, "NOTE") {
		t.Errorf("nothing ended, but: %q", out)
	}
	b.Jobs.Stop(1)
	read(t, b.Jobs, `{"id":3,"action":"stop"}`)
	out := run("printf tamam")
	if !strings.HasSuffix(out, "tamam\nNOTE: background job 1 (sleep 60) is no longer running: stopped by the user; do not start it again unless the user asks\n") {
		t.Errorf("after the user's stop = %q", out)
	}
	os.WriteFile(filepath.Join(b.Root, "dur"), nil, 0o600)
	<-b.Jobs.list[1].Done()
	// Komut başarısız olsa da, başka bir iş başlatılsa da söylenir.
	if out := run("sleep 63", "background", true); strings.Count(out, "NOTE") != 1 || !strings.Contains(out, "job 2 (") || !strings.Contains(out, "exited with code 3; read its output") {
		t.Errorf("after the crash = %q", out)
	}
	if out := run("printf tamam"); strings.Contains(out, "NOTE") {
		t.Errorf("told twice: %q", out)
	}
	// Hata çıkınca nedeni olabilecek haber bir kez yinelenir.
	for i, want := range []int{2, 0} {
		if out, err := b.Execute(context.Background(), args("false")); err == nil || strings.Count(out, "NOTE") != want {
			t.Errorf("failure %d = %q %v, want %d notes", i+1, out, err, want)
		}
	}
	b.Jobs.Stop(4)
	if out, err := b.Execute(context.Background(), args("false")); err == nil || !strings.Contains(out, "job 4 (sleep 63) is no longer running") {
		t.Errorf("failed command = %q %v", out, err)
	}
}

func TestBackgroundDropsTheTrailingAmpersand(t *testing.T) {
	b := jobTool(t)
	for in, want := range map[string]string{
		"npm run dev &":                "npm run dev",
		"nohup ./s >/dev/null 2>&1 & ": "nohup ./s >/dev/null 2>&1",
		"a &&":                         "a &&",
		`echo a\\&`:                    `echo a\\&`,
		"&":                            "&",
	} {
		// Kart da çalışacak komutu gösterir.
		if got := b.Assess(args(in, "background", true)).EditValue; got != want {
			t.Errorf("%q = %q, want %q", in, got, want)
		}
	}
	if got := b.Assess(args("sleep 1 &")).EditValue; got != "sleep 1 &" {
		t.Errorf("foreground command changed: %q", got)
	}
	if out, err := b.Execute(context.Background(), args("sleep 60 &", "background", true)); err != nil || !strings.Contains(out, "status: running") {
		t.Errorf("out=%q err=%v", out, err)
	}
	// Birleşik iş kullanıcıya sorulmadan geri çevrilir.
	for c, refused := range map[string]bool{
		"python3 -m http.server & sleep 20 && curl localhost": true,
		"a & b &":                    true,
		"a&b":                        true,
		"npm run build && npm start": false,
		"./s >log 2>&1":              false,
		"./s &>log":                  false,
		`./s "http://x/?a=1&b=2"`:    false,
		`./s 'a & b' "c \" & d"`:     false,
		`./s a\&b`:                   false,
	} {
		if as := b.Assess(args(c, "background", true)); (as.Err != nil) != refused {
			t.Errorf("%q: err = %v, want refused = %v", c, as.Err, refused)
		}
		if as := b.Assess(args(c)); as.Err != nil {
			t.Errorf("foreground %q: %v", c, as.Err)
		}
	}
	// Kullanıcının kartta yazdığı komut ise çalışır.
	edited, err := b.Assess(args("sleep 60", "background", true)).Edit("sleep 60 & sleep 61")
	if err != nil {
		t.Fatal(err)
	}
	if out, err := b.Execute(context.Background(), edited); err != nil || !strings.Contains(out, "status: running") {
		t.Errorf("out=%q err=%v", out, err)
	}
}

func TestMissingPythonSuggestsPython3(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	b := jobTool(t)
	try := func(command string, kv ...any) string {
		out, _ := b.Execute(context.Background(), args(command, kv...))
		if !strings.Contains(out, "command not found") {
			t.Fatalf("%s = %q", command, out)
		}
		return out
	}
	if out := try("python x.py"); strings.Contains(out, "HINT") {
		t.Errorf("python3 is missing too, but: %q", out)
	}
	for _, n := range []string{"python3", "pip3"} {
		os.WriteFile(filepath.Join(bin, n), []byte("#!/bin/sh\n"), 0o700)
	}
	for _, out := range []string{try("python x.py"), try("python x.py", "background", true)} {
		if !strings.Contains(out, "`python3` is installed") {
			t.Errorf("no hint: %q", out)
		}
	}
	if out := try("pip install x"); !strings.Contains(out, "`pip3` is installed") {
		t.Errorf("no hint: %q", out)
	}
	if out := try("mypython x"); strings.Contains(out, "HINT") {
		t.Errorf("wrong hint: %q", out)
	}
	// Hata metni görünmese de ipucu çıkar.
	if out, _ := b.Execute(context.Background(), args("python x.py >/dev/null 2>&1 &", "background", true)); !strings.Contains(out, "`python3` is installed") {
		t.Errorf("silent failure: %q", out)
	}
	if out, _ := b.Execute(context.Background(), args("yok-boyle python >/dev/null 2>&1; true")); strings.Contains(out, "HINT") {
		t.Errorf("hint for a command that worked: %q", out)
	}
	os.WriteFile(filepath.Join(bin, "python"), []byte("#!/bin/sh\n"), 0o700)
	if out := try("python x.py; yok-boyle"); strings.Contains(out, "HINT") {
		t.Errorf("python exists, but: %q", out)
	}
}
