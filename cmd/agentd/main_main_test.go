package main

import (
	"fmt"
	"os"
	"testing"
)

// TestMain, testlerin varsayılan yolları (~/.agentd/audit.jsonl,
// ~/.agentd/agatha.db) kullanıp gerçek ev dizinine yazmasını önler.
func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "agentd-test-home-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Setenv("HOME", home)
	os.Unsetenv("AGENTD_DB_PATH")
	code := m.Run()
	os.RemoveAll(home)
	os.Exit(code)
}
