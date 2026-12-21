package audit

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestOpenAppendsJSONLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "audit.jsonl")
	for i := 0; i < 2; i++ { // ikinci açılış eklemeli, üzerine yazmamalı
		l, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		for j := 0; j < 50; j++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if err := l.Log(Record{SessionID: "s", Event: EventToolCall, Tool: "read_file"}); err != nil {
					t.Error(err)
				}
			}()
		}
		wg.Wait()
		l.Close()
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("perm = %o, want 600", perm)
	}

	f, _ := os.Open(path)
	defer f.Close()
	lines := 0
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var r Record
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatalf("line %d not JSON: %v", lines+1, err)
		}
		if r.Time.IsZero() || r.Tool != "read_file" {
			t.Fatalf("bad record %+v", r)
		}
		lines++
	}
	if lines != 100 {
		t.Fatalf("lines = %d, want 100", lines)
	}
}

func TestNilLogger(t *testing.T) {
	var l *Logger
	if err := l.Log(Record{}); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
}
