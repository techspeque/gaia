package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// --session-path is carried into the unit, checked as the daemon checks it.
func TestServiceSessionPath(t *testing.T) {
	home := func() (string, error) { return "/home/a", nil }
	env := func(string) string { return "" }
	good := filepath.Join(t.TempDir(), "bin")
	if err := os.Mkdir(good, 0o700); err != nil {
		t.Fatal(err)
	}
	shared := filepath.Join(t.TempDir(), "shared")
	if err := os.Mkdir(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0o775); err != nil {
		t.Fatal(err)
	}
	state := "--state=/home/a/.local/state/gaia"

	for _, c := range []struct {
		args  []string
		flags []string
	}{
		{[]string{"node", "--host", "h1", "--session-path", good + "/"},
			[]string{state, "--session-path=" + good, "--host=h1"}},
		{[]string{"host", "--node", "--session-path", "none"},
			[]string{state, "--session-path=none", "--node"}},
		{[]string{"host", "--node", "--session-path", good, "--session-path", "none"},
			[]string{state, "--session-path=" + good, "--session-path=none", "--node"}},
	} {
		var errOut bytes.Buffer
		sa, code := parseServiceArgs(c.args, "linux", env, home, &errOut)
		if code != 0 || !slices.Equal(sa.flags, c.flags) {
			t.Errorf("%q: code %d flags %q, want %q (%s)", c.args, code, sa.flags, c.flags, errOut.String())
		}
	}

	for _, c := range []struct {
		args []string
		code int
		msg  string
	}{
		{[]string{"host", "--session-path", good}, 2, "--session-path needs --node"},
		{[]string{"node", "--host", "h", "--session-path", shared}, 1, "writable by group or others"},
		{[]string{"node", "--host", "h", "--session-path", "bin"}, 1, "absolute"},
		{[]string{"node", "--host", "h", "--session-path", "default"}, 1, "--session-path default is removed"},
	} {
		var errOut bytes.Buffer
		_, code := parseServiceArgs(c.args, "linux", env, home, &errOut)
		if code != c.code || !strings.Contains(errOut.String(), c.msg) {
			t.Errorf("%q: code %d, stderr %q; want %d and %q", c.args, code, errOut.String(), c.code, c.msg)
		}
	}
}

// A default directory left out of the session's PATH is one log line at
// the daemon's start, naming it and why.
func TestDaemonLogsSkippedDefault(t *testing.T) {
	skipIfNoDaemon(t)
	home := t.TempDir()
	local := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(local, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(local, 0o775); err != nil {
		t.Fatal(err)
	}
	d := startDaemonEnv(t, shortTempDir(t), []string{"HOME=" + home}, "--node", "--state", shortState(t))
	d.waitReady(t)
	d.waitLog(t, 10*time.Second, "the skipped default logged",
		loggedLine("left out of the session's PATH", local+" has mode 0775"))
}

// A refused --session-path stops the daemon before it starts.
func TestDaemonSessionPathRefused(t *testing.T) {
	shared := filepath.Join(t.TempDir(), "shared")
	if err := os.Mkdir(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0o775); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(t.TempDir(), "state")
	for _, c := range []struct {
		run  func([]string, *bytes.Buffer) int
		args []string
		code int
		msg  string
	}{
		{func(a []string, w *bytes.Buffer) int { return runNode(a, w, "linux") },
			[]string{"--host", "h", "--state", state, "--session-path", shared}, 1, "writable by group or others"},
		{func(a []string, w *bytes.Buffer) int { return runHost(a, w, "linux") },
			[]string{"--node", "--state", state, "--session-path", shared}, 1, "writable by group or others"},
		{func(a []string, w *bytes.Buffer) int { return runNode(a, w, "linux") },
			[]string{"--host", "h", "--state", state, "--session-path", "default"}, 1, "--session-path default is removed"},
		{func(a []string, w *bytes.Buffer) int { return runHost(a, w, "linux") },
			[]string{"--state", state, "--session-path", "none"}, 2, "--session-path needs --node"},
	} {
		var errOut bytes.Buffer
		if code := c.run(c.args, &errOut); code != c.code || !strings.Contains(errOut.String(), c.msg) {
			t.Errorf("%q: code %d, stderr %q; want %d and %q", c.args, code, errOut.String(), c.code, c.msg)
		}
	}
	if _, err := os.Stat(state); !os.IsNotExist(err) {
		t.Errorf("a refused start made the state directory: %v", err)
	}
}
