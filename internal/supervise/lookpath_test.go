//go:build linux || darwin

package supervise

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// lookPath searches the session's PATH in order, and a miss lists what it
// searched.
func TestLookPathListsSearched(t *testing.T) {
	first, second, wd := t.TempDir(), t.TempDir(), t.TempDir()
	agent := filepath.Join(second, "agent")
	if err := os.WriteFile(agent, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := lookPath("agent", first+":"+second, wd); err != nil || got != agent {
		t.Errorf("found: %q %v", got, err)
	}
	_, err := lookPath("nosuch", first+"::rel", wd)
	want := "not found in the session's PATH (searched " + first + ", " + wd + ", " + filepath.Join(wd, "rel") + ")"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("not found: %v, want %q", err, want)
	}
	if _, err := lookPath("nosuch", "", wd); err == nil || !strings.Contains(err.Error(), "(the session has no PATH)") {
		t.Errorf("no PATH: %v", err)
	}
}
