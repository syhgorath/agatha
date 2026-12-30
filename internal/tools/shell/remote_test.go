package shell

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/syhgorath/agatha/internal/node"
	"github.com/syhgorath/agatha/internal/security"
)

// fakeSSH, PATH'e gerçek ssh yerine script'i koyar.
func fakeSSH(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte("#!/bin/bash\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
}

func remote(t *testing.T, dir string, names ...string) *RemoteTool {
	r := &RemoteTool{Policy: security.NewEngine()}
	for _, n := range names {
		r.Nodes = append(r.Nodes, node.Node{Name: n, Host: "h-" + n, Dir: dir})
	}
	t.Cleanup(func() { r.Close() })
	return r
}

func exe(t *testing.T, r *RemoteTool, args string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return r.Execute(ctx, args)
}

// openShell, son argümanı (uzak komutu) yerelde çalıştırır.
const openShell = `exec sh -c "${@: -1}"`

func TestRemoteRunsOnTheNamedNode(t *testing.T) {
	t.Setenv("GIZLI_TOKEN", "sizmasin")
	fakeSSH(t, `export NEREDE="${@: -2:1}"; export SIZINTI="${GIZLI_TOKEN:-temiz}"; `+openShell)
	dir := t.TempDir()
	r := remote(t, dir, "web", "db")
	var live []string
	r.Output = func(node, text string, done bool) { live = append(live, node+"|"+text) }
	for _, n := range []string{"web", "db"} {
		out, err := exe(t, r, `{"node":"`+n+`","command":"echo $NEREDE; echo $SIZINTI; pwd; export X=`+n+`"}`)
		if err != nil || !strings.HasPrefix(out, "exit_code: 0\nh-"+n+"\ntemiz\n") || !strings.Contains(out, filepath.Base(dir)) {
			t.Errorf("%s: %q %v", n, out, err)
		}
	}
	if out, err := exe(t, r, `{"node":"web","command":"echo $X; false"}`); err == nil || !strings.HasPrefix(out, "exit_code: 1\nweb\n") {
		t.Errorf("the session is not kept per node: %q %v", out, err)
	}
	if all := strings.Join(live, "\n"); !strings.Contains(all, "web|h-web") || strings.Contains(all, "stty") {
		t.Errorf("live output:\n%s", all)
	}
}

func TestRemoteConnectionErrors(t *testing.T) {
	for _, c := range []struct{ ssh, want string }{
		{"No ED25519 host key is known for h and you have requested strict checking.\nHost key verification failed.", "ssh h-web"},
		{"WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED!\nHost key verification failed.", "can be an attack"},
		{"deploy@h: Permission denied (publickey).", "SSH key or ssh-agent"},
		{"ssh: connect to host h port 22: Connection refused", "Connection refused"},
	} {
		fakeSSH(t, "cat >&2 <<'X'\n"+c.ssh+"\nX\nexit 255")
		out, err := exe(t, remote(t, "/", "web"), `{"node":"web","command":"touch x"}`)
		if err == nil || out != "" || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "the command did not run") || strings.Contains(err.Error(), "AGENTD_DONE") {
			t.Errorf("%q: out=%q err=%v", c.ssh, out, err)
		}
	}
}

// Bağlantı koparsa komut yinelenmez; sonraki çağrı yeniden bağlanır.
func TestRemoteReconnects(t *testing.T) {
	dir := t.TempDir()
	fakeSSH(t, openShell)
	r := remote(t, dir, "web")
	out, err := exe(t, r, `{"node":"web","command":"echo x >> sayac; exit 255"}`)
	if err == nil || !strings.Contains(err.Error(), "connection to web was lost") {
		t.Fatalf("%q %v", out, err)
	}
	if out, err = exe(t, r, `{"node":"web","command":"wc -l < sayac"}`); err != nil || strings.Fields(out)[2] != "1" {
		t.Errorf("after reconnecting: %q %v", out, err)
	}
	if out, err = exe(t, r, `{"node":"web","command":"(exit 255)"}`); err == nil || strings.Contains(err.Error(), "lost") {
		t.Errorf("a plain exit code 255 was taken for a lost connection: %q %v", out, err)
	}
}

func TestRemoteCancelWhileConnecting(t *testing.T) {
	fakeSSH(t, "exec sleep 30")
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := remote(t, "/", "web").Execute(ctx, `{"node":"web","command":"ls"}`); err == nil || time.Since(start) > 5*time.Second {
		t.Errorf("err=%v after %v", err, time.Since(start))
	}
}

func TestRemoteAssess(t *testing.T) {
	r := remote(t, "/srv", "web", "db")
	assess := func(node, cmd string) security.Assessment {
		return r.Assess(fmt.Sprintf(`{"node":%q,"command":%q}`, node, cmd))
	}
	read, change := assess("web", "ls"), assess("web", "systemctl restart app")
	if read.Decision != security.PolicyRequiresApproval || read.Risk != security.RiskMedium || change.Decision != security.PolicyRequiresApproval || change.Risk != security.RiskHigh {
		t.Errorf("read %v/%v, change %v/%v", read.Decision, read.Risk, change.Decision, change.Risk)
	}
	if !strings.Contains(change.Summary, "web · h-web:/srv") {
		t.Errorf("the card does not name the machine: %s", change.Summary)
	}
	if !change.Scope.Covers(*assess("web", "systemctl restart app").Scope) || change.Scope.Covers(*assess("db", "systemctl restart app").Scope) || change.Scope.Covers(*assess("web", "systemctl stop app").Scope) {
		t.Error("the session grant has the wrong scope")
	}
	if !assess("web", "ls | sh").OnceOnly {
		t.Error("a pipe got a session grant")
	}
	if d := assess("web", "sudo ls").Decision; d != security.PolicyBlocked {
		t.Errorf("sudo: %v", d)
	}
	if _, err := exe(t, r, `{"node":"web","command":"sudo ls"}`); err == nil || !strings.Contains(err.Error(), "PERMISSION_DENIED") {
		t.Errorf("sudo ran: %v", err)
	}
	for _, args := range []string{`{"node":"x","command":"ls"}`, `{"node":"web"}`, `{"node":"web","command":"ls","timeout_sec":999}`, `{`} {
		if r.Assess(args).Err == nil {
			t.Errorf("%s was accepted", args)
		}
	}
	if edited, err := change.Edit("uptime"); err != nil || !strings.Contains(edited, `"node":"web"`) || !strings.Contains(edited, "uptime") {
		t.Errorf("edit: %s %v", edited, err)
	}
}

// Gerçek ssh ve bu testin 127.0.0.1'de açtığı geçici sshd ile. ssh yalnızca
// geçici ayarları okur; kullanıcının ~/.ssh klasörü kullanılmaz.
func TestRemoteOverRealSSH(t *testing.T) {
	sshPath, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("ssh yok")
	}
	sshd := "/usr/sbin/sshd"
	if _, err := os.Stat(sshd); err != nil {
		t.Skip("sshd yok")
	}
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	p := func(n string) string { return filepath.Join(dir, n) }
	for _, k := range []string{"host", "client"} {
		if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", p(k)).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	put := func(name, body string) {
		if err := os.WriteFile(p(name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	pub, _ := os.ReadFile(p("client.pub"))
	hostPub, _ := os.ReadFile(p("host.pub"))
	put("authorized", string(pub))
	put("sshd_config", fmt.Sprintf("Port %d\nListenAddress 127.0.0.1\nHostKey %s\nAuthorizedKeysFile %s\nPidFile none\nStrictModes no\nUsePAM no\nPasswordAuthentication no\nKbdInteractiveAuthentication no\n", port, p("host"), p("authorized")))
	put("ssh_config", fmt.Sprintf("Host *\n  HostName 127.0.0.1\n  Port %d\n  User %s\n  IdentityFile %s\n  IdentitiesOnly yes\n  UserKnownHostsFile %s\n  GlobalKnownHostsFile /dev/null\n", port, me.Username, p("client"), p("known")))
	logFile, err := os.Create(p("log")) // boru olsaydı açık bağlantılar Wait'i bekletirdi
	if err != nil {
		t.Fatal(err)
	}
	defer logFile.Close()
	log := func() string { b, _ := os.ReadFile(p("log")); return string(b) }
	srv := exec.Command(sshd, "-D", "-e", "-f", p("sshd_config"))
	srv.Stderr = logFile
	if err := srv.Start(); err != nil {
		t.Skipf("sshd başlatılamadı: %v", err)
	}
	stopped := false
	stop := func() {
		if !stopped {
			stopped = true
			srv.Process.Kill()
			srv.Wait()
		}
	}
	defer stop()
	for i := 0; ; i++ {
		c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
		if err == nil {
			c.Close()
			break
		}
		if i == 50 {
			stop()
			t.Skipf("sshd bu makinede çalışmadı: %s", log())
		}
		time.Sleep(100 * time.Millisecond)
	}
	fakeSSH(t, fmt.Sprintf(`exec %s -F %s "$@"`, sshPath, p("ssh_config")))

	r := remote(t, dir, "web")
	if _, err := exe(t, r, `{"node":"web","command":"touch olmamali"}`); err == nil || !strings.Contains(err.Error(), "not known yet") {
		t.Fatalf("connected to an unknown machine: %v", err)
	}
	if _, err := os.Stat(p("olmamali")); err == nil {
		t.Fatal("the command ran without a verified host key")
	}
	put("known", fmt.Sprintf("[127.0.0.1]:%d %s", port, hostPub))
	out, err := exe(t, r, `{"node":"web","command":"pwd; echo \"uzak $((40+2))\"; cat <<X\n~.\nX\nfalse"}`)
	if err == nil || !strings.HasPrefix(out, "exit_code: 1\n") || !strings.Contains(out, "uzak 42\n~.\n") || !strings.Contains(out, filepath.Base(dir)) {
		stop()
		t.Fatalf("out=%q err=%v\nsshd: %s", out, err, log())
	}
	if _, err := exe(t, r, `{"node":"web","command":"export KALICI=evet; sleep 20","timeout_sec":1}`); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Errorf("timeout: %v", err)
	}
	if out, err := exe(t, r, `{"node":"web","command":"echo $KALICI"}`); err != nil || out != "exit_code: 0\nevet\n" {
		t.Errorf("the session did not survive Ctrl-C: %q %v", out, err)
	}
	// Kimliği değişen makineye bağlanılmaz.
	put("known", fmt.Sprintf("[127.0.0.1]:%d %s", port, pub))
	if _, err := exe(t, remote(t, dir, "web"), `{"node":"web","command":"ls"}`); err == nil || !strings.Contains(err.Error(), "identity key changed") {
		t.Errorf("changed host key: %v", err)
	}
}
