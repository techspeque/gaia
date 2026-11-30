//go:build linux || darwin

package node

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/techspeque/gaia/internal/core"
)

// mkdirMode makes dir with exactly mode, whatever the umask.
func mkdirMode(t *testing.T, dir string, mode os.FileMode) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, mode); err != nil {
		t.Fatal(err)
	}
	return dir
}

// copyAgent puts a copy of the fake agent in dir under name.
func copyAgent(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(fakeAgent)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, b, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSessionPathDefaults(t *testing.T) {
	uid := os.Getuid()
	home := t.TempDir()
	local := mkdirMode(t, filepath.Join(home, ".local", "bin"), 0o755)

	// Missing ~/.opencode/bin is left out.
	sp, err := NewSessionPath(nil, home, uid)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := sp.Dirs(); err != nil || !slices.Equal(got, []string{local}) {
		t.Errorf("defaults, opencode missing: %q %v", got, err)
	}

	// Writable by group: left out by default, without an error.
	oc := mkdirMode(t, filepath.Join(home, ".opencode", "bin"), 0o775)
	if got, err := sp.Dirs(); err != nil || !slices.Equal(got, []string{local}) {
		t.Errorf("defaults, opencode 0775: %q %v", got, err)
	}
	// Checked at every call: once fixed, it is added.
	mkdirMode(t, oc, 0o755)
	if got, err := sp.Dirs(); err != nil || !slices.Equal(got, []string{local, oc}) {
		t.Errorf("defaults, both good: %q %v", got, err)
	}
	// Owned by another user: left out.
	other, err := NewSessionPath(nil, home, uid+1)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := other.Dirs(); err != nil || len(got) != 0 {
		t.Errorf("defaults of another uid: %q %v", got, err)
	}
	// none adds nothing; a nil SessionPath neither.
	none, err := NewSessionPath([]string{SessionPathNone}, home, uid)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := none.Dirs(); err != nil || len(got) != 0 {
		t.Errorf("none: %q %v", got, err)
	}
	if got, err := (*SessionPath)(nil).Dirs(); err != nil || len(got) != 0 {
		t.Errorf("nil: %q %v", got, err)
	}
}

func TestSessionPathOverride(t *testing.T) {
	uid := os.Getuid()
	home := t.TempDir()
	local := mkdirMode(t, filepath.Join(home, ".local", "bin"), 0o755)
	mine := mkdirMode(t, filepath.Join(t.TempDir(), "agents"), 0o755)
	shared := mkdirMode(t, filepath.Join(t.TempDir(), "shared"), 0o775)
	worldW := mkdirMode(t, filepath.Join(t.TempDir(), "world"), 0o757)

	// Replacing the defaults.
	sp, err := NewSessionPath([]string{mine}, home, uid)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := sp.Dirs(); err != nil || !slices.Equal(got, []string{mine}) {
		t.Errorf("replaced: %q %v", got, err)
	}
	// Extending them; a repeated directory once.
	sp, err = NewSessionPath([]string{SessionPathDefault, mine + "/", mine}, home, uid)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := sp.Dirs(); err != nil || !slices.Equal(got, []string{local, mine}) {
		t.Errorf("extended: %q %v", got, err)
	}

	// Refused when named, saying why.
	for name, tc := range map[string]struct {
		values []string
		uid    int
		want   string
	}{
		"group writable":  {[]string{shared}, uid, "writable by group or others"},
		"other writable":  {[]string{worldW}, uid, "writable by group or others"},
		"another owner":   {[]string{mine}, uid + 1, "owned by uid"},
		"missing":         {[]string{filepath.Join(mine, "nope")}, uid, "does not exist"},
		"a file":          {[]string{copyAgent(t, mine, "f")}, uid, "is not a directory"},
		"relative":        {[]string{"bin"}, uid, "absolute"},
		"none and a dir":  {[]string{SessionPathNone, mine}, uid, "cannot be combined"},
		"default, shared": {[]string{SessionPathDefault, shared}, uid, "writable by group or others"},
	} {
		_, err := NewSessionPath(tc.values, home, tc.uid)
		if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "--session-path") {
			t.Errorf("%s: %v, want an error saying %q", name, err, tc.want)
		}
	}

	// A named directory that goes bad later refuses the start, not skipped.
	sp, err = NewSessionPath([]string{mine}, home, uid)
	if err != nil {
		t.Fatal(err)
	}
	mkdirMode(t, mine, 0o775)
	_, err = sp.Dirs()
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Details[core.DetailReason] != "start_failed" ||
		!strings.Contains(ce.Message, mine) || !strings.Contains(ce.Message, "writable by group or others") {
		t.Errorf("named dir gone bad: %v", err)
	}
}

func TestWithSessionPath(t *testing.T) {
	for name, tc := range map[string]struct {
		env, dirs, want []string
	}{
		"appended last": {[]string{"A=1", "PATH=/usr/bin:/bin"}, []string{"/h/.local/bin", "/h/.opencode/bin"},
			[]string{"A=1", "PATH=/usr/bin:/bin:/h/.local/bin:/h/.opencode/bin"}},
		"already there": {[]string{"PATH=/h/.local/bin:/usr/bin"}, []string{"/h/.local/bin"},
			[]string{"PATH=/h/.local/bin:/usr/bin"}},
		"no PATH":        {[]string{"A=1"}, []string{"/x"}, []string{"A=1", "PATH=/x"}},
		"empty PATH":     {[]string{"PATH="}, []string{"/x"}, []string{"PATH=/x"}},
		"nothing to add": {[]string{"PATH=/bin"}, nil, []string{"PATH=/bin"}},
	} {
		in := slices.Clone(tc.env)
		if got := withSessionPath(in, tc.dirs); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
		if !slices.Equal(in, tc.env) {
			t.Errorf("%s: the base environment was changed", name)
		}
	}
}

// A client found only in an added directory starts; a system directory
// wins over an added one; the error lists what was searched.
func TestSessionPathResolution(t *testing.T) {
	added := mkdirMode(t, filepath.Join(t.TempDir(), "added"), 0o755)
	system := mkdirMode(t, filepath.Join(t.TempDir(), "system"), 0o755)
	inAdded := copyAgent(t, added, "myagent")
	wd := t.TempDir()

	env := withSessionPath([]string{"PATH=" + system}, []string{added})
	if got, err := resolveClient("myagent", env, wd); err != nil || got != inAdded {
		t.Errorf("only in the added directory: %q %v", got, err)
	}
	inSystem := copyAgent(t, system, "myagent")
	if got, err := resolveClient("myagent", env, wd); err != nil || got != inSystem {
		t.Errorf("in both: %q %v, want the system directory's", got, err)
	}
	_, err := resolveClient("nosuchagent", append(env, "PATH="+system+"::rel"), wd)
	want := "not found in the session's PATH (searched " + system + ", " + wd + ", " + filepath.Join(wd, "rel") + ")"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("not found: %v, want %q", err, want)
	}
	if _, err := resolveClient("nosuchagent", []string{"A=1"}, wd); err == nil || !strings.Contains(err.Error(), "the session has no PATH") {
		t.Errorf("no PATH: %v", err)
	}
}

func TestStartSessionWithSessionPath(t *testing.T) {
	m := openManager(t, baseConfig(newRoot(t), nil))
	added := mkdirMode(t, filepath.Join(t.TempDir(), "added"), 0o755)
	copyAgent(t, added, "myagent")
	sp, err := NewSessionPath([]string{added}, t.TempDir(), os.Getuid())
	if err != nil {
		t.Fatal(err)
	}
	local := &LocalSessions{Manager: m, WorkDir: t.TempDir(), SessionPath: sp,
		Env: func() []string { return []string{"PATH=/usr/bin:/bin"} }}
	ctx := ctxT(t)

	id := newID(t)
	if _, err := local.StartSession(ctx, core.NodeStartRequest{
		ID: id, Mode: core.SessionHeadless, Argv: []string{"myagent", "env:PATH"},
	}); err != nil {
		t.Fatalf("start: %v", err)
	}
	waitState(t, m, id, core.SessionExited)
	if out := scrollbackOf(t, m, id); !strings.Contains(out, "PATH=/usr/bin:/bin:"+added+"\n") {
		t.Errorf("output:\n%s", out)
	}

	// The named directory goes bad: the start is refused, nothing recorded.
	mkdirMode(t, added, 0o777)
	_, err = local.StartSession(ctx, core.NodeStartRequest{
		ID: newID(t), Mode: core.SessionHeadless, Argv: []string{"myagent"},
	})
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Details[core.DetailReason] != "start_failed" || ce.Details[core.DetailSessionState] != "" {
		t.Errorf("bad named directory: %v", err)
	}
	if n := len(m.List()); n != 1 {
		t.Errorf("%d sessions, want 1", n)
	}
}
