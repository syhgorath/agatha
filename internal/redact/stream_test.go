package redact

import (
	"strings"
	"testing"
)

// Sır hangi noktadan bölünürse bölünsün hiçbir parçası görünmez.
func TestStreamHidesSplitSecrets(t *testing.T) {
	key := "sk-proj-" + strings.Repeat("Ab1", 12)
	pem := "-----BEGIN RSA PRIVATE KEY-----\nMIIgizli1\nMIIgizli2\n-----END RSA PRIVATE KEY-----"
	text := "önce\nAPI " + key + " son\n" + pem + "\nsonra " + key
	for size := 1; size <= len(text); size++ {
		s := &Stream{Redactor: New()}
		var got []string
		for i := 0; i < len(text); i += size {
			got = append(got, s.Write(text[i:min(i+size, len(text))])...)
		}
		got = append(got, s.Flush()...)
		want := "önce|API [REDACTED_SECRET] son|[REDACTED_SECRET]|sonra [REDACTED_SECRET]"
		if g := strings.Join(got, "|"); g != want {
			t.Fatalf("size %d: %q", size, g)
		}
	}
}

func TestStreamLongLineAndUnfinishedKey(t *testing.T) {
	s := &Stream{Redactor: New()}
	if got := s.Write(strings.Repeat("a", maxStreamLine)); len(got) != 0 {
		t.Fatal("an unfinished line was emitted")
	}
	s.Write("gizli")
	if got := strings.Join(s.Write("x\nkısa\n"), "|"); got != "(çok uzun satır gösterilmedi)|kısa" {
		t.Fatalf("%.80q", got)
	}
	// Yarıda kesilen komutun anahtarı sonraki komutun çıktısını yutmaz.
	s.Write("-----BEGIN PRIVATE KEY-----\nMII")
	if got := s.Flush(); len(got) != 0 {
		t.Fatalf("%q", got)
	}
	if got := s.Write("ok\n"); len(got) != 1 || got[0] != "ok" {
		t.Fatalf("%q", got)
	}
}
