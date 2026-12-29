package agent

import (
	"log/slog"
	"testing"

	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/router"
)

// Uzak güçlü modele giden metin maskelenir; onun anahtarı da maskelenenlerdendir.
func TestRemoteStrongModelIsRedacted(t *testing.T) {
	const key = "ozel-anahtar-9f8e7d6c5b"
	for url, remote := range map[string]bool{"https://api.example.com/v1": true, "http://localhost:11434/v1": false, "http://192.168.1.5/v1": false} {
		st := &StrongModel{BaseURL: url, APIKey: key, Model: "b"}
		r := newRouter(Options{Model: "a", Strong: st, Logger: slog.New(slog.DiscardHandler)}, nil, llm.DefaultRetry, nil, NewRedactor("", st))
		if (r.Redact != nil) != remote || r.Mode != router.Auto {
			t.Errorf("%s: redact=%v mode=%q", url, r.Redact != nil, r.Mode)
		}
		if remote && r.Redact("x "+key) == "x "+key {
			t.Error("the strong model's key is not redacted")
		}
	}
}
