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

// dirsOf calls sp.Dirs and fails the test on an error.
func dirsOf(t *testing.T, sp *SessionPath) (named, defaults []string) {
	t.Helper()
	named, defaults, err := sp.Dirs()
	if err != nil {
		t.Fatalf("Dirs: %v", err)
	}
	return named, defaults
}

func TestSessionPathDefaults(t *testing.T) {
	uid := os.Getuid()
	home := t.TempDir()
	local := mkdirMode(t, filepath.Join(home, ".local", "bin"), 0o755)

	// No value: the defaults. Missing ~/.opencode/bin is left out.
	sp, err := NewSessionPath(nil, home, uid)
	if err != nil {
		t.Fatal(err)
	}
	if n, d := dirsOf(t, sp); len(n) != 0 || !slices.Equal(d, []string{local}) {
		t.Errorf("defaults, opencode missing: %q %q", n, d)
	}

	// Writable by group: left out, without an error.
	oc := mkdirMode(t, filepath.Join(home, ".opencode", "bin"), 0o775)
	if _, d := dirsOf(t, sp); !slices.Equal(d, []string{local}) {
		t.Errorf("defaults, opencode 0775: %q", d)
	}
	// Checked at every call: once fixed, it is added.
	mkdirMode(t, oc, 0o755)
	if _, d := dirsOf(t, sp); !slices.Equal(d, []string{local, oc}) {
		t.Errorf("defaults, both good: %q", d)
	}
	// Owned by another user: left out.
	other, err := NewSessionPath(nil, home, uid+1)
	if err != nil {
		t.Fatal(err)
	}
	if n, d := dirsOf(t, other); len(n)+len(d) != 0 {
		t.Errorf("defaults of another uid: %q %q", n, d)
	}
	// none alone adds nothing; a nil SessionPath neither.
	none, err := NewSessionPath([]string{SessionPathNone}, home, uid)
	if err != nil {
		t.Fatal(err)
	}
	if n, d := dirsOf(t, none); len(n)+len(d) != 0 {
		t.Errorf("none: %q %q", n, d)
	}
	if n, d := dirsOf(t, nil); len(n)+len(d) != 0 {
		t.Errorf("nil: %q %q", n, d)
	}
}

func TestSessionPathNamed(t *testing.T) {
	uid := os.Getuid()
	home := t.TempDir()
	local := mkdirMode(t, filepath.Join(home, ".local", "bin"), 0o755)
	mine := mkdirMode(t, filepath.Join(t.TempDir(), "agents"), 0o755)
	more := mkdirMode(t, filepath.Join(t.TempDir(), "more"), 0o755)
	shared := mkdirMode(t, filepath.Join(t.TempDir(), "shared"), 0o775)
	worldW := mkdirMode(t, filepath.Join(t.TempDir(), "world"), 0o757)

	// Named directories keep the defaults; a repeated one is there once.
	sp, err := NewSessionPath([]string{more, mine + "/", mine}, home, uid)
	if err != nil {
		t.Fatal(err)
	}
	if n, d := dirsOf(t, sp); !slices.Equal(n, []string{more, mine}) || !slices.Equal(d, []string{local}) {
		t.Errorf("named: %q %q", n, d)
	}
	// none with a named directory: that directory, no defaults, in either
	// order.
	for _, values := range [][]string{{mine, SessionPathNone}, {SessionPathNone, mine}} {
		sp, err := NewSessionPath(values, home, uid)
		if err != nil {
			t.Fatal(err)
		}
		if n, d := dirsOf(t, sp); !slices.Equal(n, []string{mine}) || len(d) != 0 {
			t.Errorf("%q: %q %q", values, n, d)
		}
	}
	// A default directory named is named, and not a default as well.
	sp, err = NewSessionPath([]string{local}, home, uid)
	if err != nil {
		t.Fatal(err)
	}
	if n, d := dirsOf(t, sp); !slices.Equal(n, []string{local}) || len(d) != 0 {
		t.Errorf("a default named: %q %q", n, d)
	}

	// Refused when named, saying why.
	for name, tc := range map[string]struct {
		values []string
		uid    int
		want   string
	}{
		"group writable": {[]string{shared}, uid, "writable by group or others"},
		"other writable": {[]string{worldW}, uid, "writable by group or others"},
		"another owner":  {[]string{mine}, uid + 1, "owned by uid"},
		"missing":        {[]string{filepath.Join(mine, "nope")}, uid, "does not exist"},
		"a file":         {[]string{copyAgent(t, mine, "f")}, uid, "is not a directory"},
		"relative":       {[]string{"bin"}, uid, "absolute"},
		"default":        {[]string{SessionPathDefault}, uid, "--session-path default is removed: the defaults"},
		"default, a dir": {[]string{mine, SessionPathDefault}, uid, "unless --session-path none"},
		"none, shared":   {[]string{SessionPathNone, shared}, uid, "writable by group or others"},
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
	_, _, err = sp.Dirs()
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Details[core.DetailReason] != "start_failed" ||
		!strings.Contains(ce.Message, mine) || !strings.Contains(ce.Message, "writable by group or others") {
		t.Errorf("named dir gone bad: %v", err)
	}
}

func TestWithSessionPath(t *testing.T) {
	for name, tc := range map[string]struct {
		env, named, defaults, want []string
	}{
		"named first, defaults last": {[]string{"A=1", "PATH=/usr/bin:/bin"}, []string{"/opt/a", "/opt/b"}, []string{"/h/.local/bin", "/h/.opencode/bin"},
			[]string{"A=1", "PATH=/opt/a:/opt/b:/usr/bin:/bin:/h/.local/bin:/h/.opencode/bin"}},
		"a default already on PATH": {[]string{"PATH=/h/.local/bin:/usr/bin"}, nil, []string{"/h/.local/bin"},
			[]string{"PATH=/h/.local/bin:/usr/bin"}},
		"a named one already on PATH": {[]string{"PATH=/usr/bin:/opt/a"}, []string{"/opt/a"}, nil,
			[]string{"PATH=/opt/a:/usr/bin"}},
		"no PATH":        {[]string{"A=1"}, []string{"/x"}, []string{"/y"}, []string{"A=1", "PATH=/x:/y"}},
		"empty PATH":     {[]string{"PATH="}, nil, []string{"/x"}, []string{"PATH=/x"}},
		"nothing to add": {[]string{"PATH=/bin"}, nil, nil, []string{"PATH=/bin"}},
	} {
		in := slices.Clone(tc.env)
		if got := withSessionPath(in, tc.named, tc.defaults); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
		if !slices.Equal(in, tc.env) {
			t.Errorf("%s: the base environment was changed", name)
		}
	}
}

// A named directory wins over a system one, and a system one over a
// default; a default alone is found; the error lists named, PATH and
// default directories in that order.
func TestSessionPathResolution(t *testing.T) {
	named := mkdirMode(t, filepath.Join(t.TempDir(), "named"), 0o755)
	system := mkdirMode(t, filepath.Join(t.TempDir(), "system"), 0o755)
	def := mkdirMode(t, filepath.Join(t.TempDir(), "default"), 0o755)
	wd := t.TempDir()
	env := withSessionPath([]string{"PATH=" + system}, []string{named}, []string{def})

	inDefault := copyAgent(t, def, "a1")
	if got, err := resolveClient("a1", env, wd); err != nil || got != inDefault {
		t.Errorf("only in the default: %q %v", got, err)
	}
	inSystem := copyAgent(t, system, "a1")
	if got, err := resolveClient("a1", env, wd); err != nil || got != inSystem {
		t.Errorf("in system and default: %q %v, want the system directory's", got, err)
	}
	inNamed := copyAgent(t, named, "a1")
	if got, err := resolveClient("a1", env, wd); err != nil || got != inNamed {
		t.Errorf("in named and system: %q %v, want the named directory's", got, err)
	}

	_, err := resolveClient("nosuchagent", env, wd)
	want := "not found in the session's PATH (searched " + named + ", " + system + ", " + def + ")"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("not found: %v, want %q", err, want)
	}
	_, err = resolveClient("nosuchagent", append(env, "PATH="+system+"::rel"), wd)
	want = "not found in the session's PATH (searched " + system + ", " + wd + ", " + filepath.Join(wd, "rel") + ")"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("not found, relative entries: %v, want %q", err, want)
	}
	if _, err := resolveClient("nosuchagent", []string{"A=1"}, wd); err == nil || !strings.Contains(err.Error(), "the session has no PATH") {
		t.Errorf("no PATH: %v", err)
	}
}

func TestStartSessionWithSessionPath(t *testing.T) {
	m := openManager(t, baseConfig(newRoot(t), nil))
	home := t.TempDir()
	local := mkdirMode(t, filepath.Join(home, ".local", "bin"), 0o755)
	named := mkdirMode(t, filepath.Join(t.TempDir(), "named"), 0o755)
	copyAgent(t, named, "myagent")
	sp, err := NewSessionPath([]string{named}, home, os.Getuid())
	if err != nil {
		t.Fatal(err)
	}
	local2 := &LocalSessions{Manager: m, WorkDir: t.TempDir(), SessionPath: sp,
		Env: func() []string { return []string{"PATH=/usr/bin:/bin"} }}
	ctx := ctxT(t)

	id := newID(t)
	if _, err := local2.StartSession(ctx, core.NodeStartRequest{
		ID: id, Mode: core.SessionHeadless, Argv: []string{"myagent", "env:PATH"},
	}); err != nil {
		t.Fatalf("start: %v", err)
	}
	waitState(t, m, id, core.SessionExited)
	if out := scrollbackOf(t, m, id); !strings.Contains(out, "PATH="+named+":/usr/bin:/bin:"+local+"\n") {
		t.Errorf("output:\n%s", out)
	}

	// The named directory goes bad: the start is refused, nothing recorded.
	mkdirMode(t, named, 0o777)
	_, err = local2.StartSession(ctx, core.NodeStartRequest{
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
