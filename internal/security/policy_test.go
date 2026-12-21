package security

import "testing"

func TestEvaluate(t *testing.T) {
	e := NewEngine()
	cases := []struct {
		cmd  string
		want PolicyDecision
	}{
		{"ls -la", PolicyAllowed},
		{"/bin/ls", PolicyAllowed},
		{"git status", PolicyAllowed},
		{"git add main.go", PolicyRequiresApproval}, // "dd" alt dizgisi engellememeli
		{"cat a.txt; rm -rf ~", PolicyBlocked},
		{"cat a.txt; rm b.txt", PolicyRequiresApproval}, // zincirleme allowlist'i atlatamaz
		{"echo x > main.go", PolicyRequiresApproval},
		{"find . -name '*.go'", PolicyRequiresApproval}, // tırnak: güvenli taraf
		{"find . -delete", PolicyRequiresApproval},
		{"git branch -vD old", PolicyRequiresApproval},
		{"tail -fn 20 app.log", PolicyRequiresApproval},
		{"/bin/dd if=/dev/zero of=x", PolicyBlocked},
		{"rm -r -f /", PolicyBlocked},
		{"rm -rf /tmp/build", PolicyRequiresApproval},
		{"sudo ls", PolicyBlocked},
		{"go test ./...", PolicyRequiresApproval},
	}
	for _, c := range cases {
		if got := e.Evaluate(c.cmd); got != c.want {
			t.Errorf("Evaluate(%q) = %v, want %v", c.cmd, got, c.want)
		}
	}
}
