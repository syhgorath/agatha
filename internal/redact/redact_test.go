package redact

import (
	"strings"
	"testing"
)

const pemKey = `-----BEGIN OPENSSH PRIVATE KEY-----
b3BlbnNzaC1rZXktdjEAAAAABG5vbmUAAAAEbm9uZQAAAAAAAAABAAAAMwAAAAtzc2gtZW
QyNTUxOQAAACDx2l0Y9o1zM9rR3kO6rX0FqPp6fC0vVv8z1mGd3kQwAAAAAJjA4K8wwOCv
-----END OPENSSH PRIVATE KEY-----`

func TestRedactRules(t *testing.T) {
	cases := []struct {
		name, in, want string
		n              int
	}{
		{"pem block", "before\n" + pemKey + "\nafter", "before\n[REDACTED_SECRET]\nafter", 1},
		{"truncated pem block", "x\n-----BEGIN RSA PRIVATE KEY-----\nMIIEpAIBAAKCAQEA\n(kırpıldı)", "x\n[REDACTED_SECRET]", 1},
		{"public key is fine", "-----BEGIN PUBLIC KEY-----\nMIIB\n-----END PUBLIC KEY-----", "-----BEGIN PUBLIC KEY-----\nMIIB\n-----END PUBLIC KEY-----", 0},
		{"openai key", "key: sk-proj-abcdefghijklmnopqrstuvwx1234", "key: [REDACTED_SECRET]", 1},
		{"anthropic key", "sk-ant-api03-abcdefghijklmnopqrstuvwxyz012345", "[REDACTED_SECRET]", 1},
		{"github token", "token ghp_abcdefghijklmnopqrstuvwxyz0123456789", "token [REDACTED_SECRET]", 1},
		{"aws key", "AKIAIOSFODNN7EXAMPLE", "[REDACTED_SECRET]", 1},
		{"jwt", "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U", "[REDACTED_SECRET]", 1},
		{"bearer header", "Authorization: Bearer abc.def-ghi_jkl", "Authorization: Bearer [REDACTED_SECRET]", 1},
		// Yorum satırındaki atama da maskelenir: devre dışı bırakılmış gerçek bir anahtar olabilir.
		{"env file", "DB_HOST=localhost\nDB_PASSWORD=hunter2hunter2\nexport STRIPE_SECRET_KEY=\"rk_live_xyz\"\n# API_KEY=old-key",
			"DB_HOST=localhost\nDB_PASSWORD=[REDACTED_SECRET]\nexport STRIPE_SECRET_KEY=\"[REDACTED_SECRET]\"\n# API_KEY=[REDACTED_SECRET]", 3},
		{"inline assignment", "edit_file PASSWORD=hunter2 && env API_KEY=abc go run .", "edit_file PASSWORD=[REDACTED_SECRET] && env API_KEY=[REDACTED_SECRET] go run .", 2},
		{"getenv call untouched", `os.Getenv("API_KEY")`, `os.Getenv("API_KEY")`, 0},
		{"aws credentials file", "[default]\naws_access_key_id = AKIAIOSFODNN7EXAMPLE\naws_secret_access_key = wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY\nregion = eu-west-1",
			"[default]\naws_access_key_id = [REDACTED_SECRET]\naws_secret_access_key = [REDACTED_SECRET]\nregion = eu-west-1", 2},
		{"yaml style", "  GITHUB_TOKEN: abc123", "  GITHUB_TOKEN: [REDACTED_SECRET]", 1},
		{"json field", `{"user":"a","password":"p@ss w0rd","api_key":"xyz"}`, `{"user":"a","password":"[REDACTED_SECRET]","api_key":"[REDACTED_SECRET]"}`, 2},
		{"source code untouched", "apiKey := os.Getenv(\"OPENAI_API_KEY\")\ntoken, err := parse(x)", "apiKey := os.Getenv(\"OPENAI_API_KEY\")\ntoken, err := parse(x)", 0},
		{"empty env value", "API_KEY=\n", "API_KEY=\n", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, n := New().Redact(c.in)
			if got != c.want || n != c.n {
				t.Fatalf("got %q (%d), want %q (%d)", got, n, c.want, c.n)
			}
		})
	}
}

func TestRedactKnownSecrets(t *testing.T) {
	r := New("my-very-secret-value", "short", "", "my-very-secret")
	got, n := r.Redact("a my-very-secret-value b my-very-secret c short")
	if got != "a [REDACTED_SECRET] b [REDACTED_SECRET] c short" || n != 2 {
		t.Fatalf("got %q (%d)", got, n)
	}

	// Bilinen sır olarak maskelenen değer, kural tarafından tekrar sayılmaz.
	got, n = New("hunter2hunter2").Redact("PASSWORD=hunter2hunter2")
	if got != "PASSWORD=[REDACTED_SECRET]" || n != 1 {
		t.Fatalf("got %q (%d)", got, n)
	}
}

func TestNilRedactorAppliesRules(t *testing.T) {
	var r *Redactor
	got, _ := r.Redact("TOKEN=abc")
	if strings.Contains(got, "abc") {
		t.Fatalf("got %q", got)
	}
}
