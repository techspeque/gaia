//go:build linux || darwin

package node

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/techspeque/gaia/internal/core"
)

// On Linux the user runtime directory is chosen when it is an absolute
// directory; anywhere else, or without one, the session directory.
func TestLoginRoot(t *testing.T) {
	rd := t.TempDir()
	file := filepath.Join(rd, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		goos, runtimeDir, node, want string
	}{
		{"linux", rd, "node-a", filepath.Join(rd, "gaia", "node-a", "sessions")},
		{"linux", rd, "", filepath.Join(rd, "gaia", "node", "sessions")},
		{"linux", "", "node-a", ""},
		{"linux", filepath.Join(rd, "missing"), "node-a", ""},
		{"linux", file, "node-a", ""},
		{"linux", "relative/run", "node-a", ""},
		{"darwin", rd, "node-a", ""},
		{"windows", rd, "node-a", ""},
	} {
		if got := loginRoot(c.goos, c.runtimeDir, c.node); got != c.want {
			t.Errorf("loginRoot(%s, %q, %q) = %q, want %q", c.goos, c.runtimeDir, c.node, got, c.want)
		}
	}
}

// With XDG_RUNTIME_DIR unset (a service installed from a shell without
// it), Linux finds the user's /run/user/<uid> when it is the user's own
// and closed to others; one open to the group, another user's, a file or
// a missing one is not used, and nothing is looked up off Linux.
func TestRuntimeDirFallback(t *testing.T) {
	uid := os.Getuid()
	root := t.TempDir()
	mine := mkdirMode(t, filepath.Join(root, strconv.Itoa(uid)), 0o700)
	if got := runtimeDir("linux", "", root, uid); got != mine {
		t.Errorf("unset, private %s: %q", mine, got)
	}
	xdg := t.TempDir()
	if got := runtimeDir("linux", xdg, root, uid); got != xdg {
		t.Errorf("set to a directory: %q, want the variable's", got)
	}
	// Set but unusable: a missing directory, a file, a relative path. The
	// private /run/user/<uid> is used instead.
	xdgFile := filepath.Join(xdg, "file")
	if err := os.WriteFile(xdgFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{filepath.Join(xdg, "missing"), xdgFile, "relative/run"} {
		if got := runtimeDir("linux", bad, root, uid); got != mine {
			t.Errorf("set to unusable %q: %q, want %s", bad, got, mine)
		}
		if got := runtimeDir("darwin", bad, root, uid); got != "" {
			t.Errorf("darwin, set to unusable %q: %q", bad, got)
		}
	}
	if got := runtimeDir("darwin", "", root, uid); got != "" {
		t.Errorf("darwin: %q", got)
	}
	if got := runtimeDir("linux", "", root, uid+1); got != "" {
		t.Errorf("another uid's (missing) directory: %q", got)
	}
	mkdirMode(t, mine, 0o750)
	if got := runtimeDir("linux", "", root, uid); got != "" {
		t.Errorf("open to the group: %q", got)
	}
	if uid != 0 {
		// Owned by uid, looked up as another: not that user's own.
		other := mkdirMode(t, filepath.Join(root, strconv.Itoa(uid+1)), 0o700)
		if got := runtimeDir("linux", "", root, uid+1); got != "" {
			t.Errorf("owned by another user: %q (%s)", got, other)
		}
	}
	file := filepath.Join(t.TempDir(), strconv.Itoa(uid))
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := runtimeDir("linux", "", filepath.Dir(file), uid); got != "" {
		t.Errorf("a file: %q", got)
	}

	// A Linux manager uses it: the login directories go there, not on disk
	// in the state directory.
	if runtime.GOOS != "linux" {
		return
	}
	mkdirMode(t, mine, 0o700)
	old := runUserRoot
	runUserRoot = root
	t.Cleanup(func() { runUserRoot = old })
	t.Setenv("XDG_RUNTIME_DIR", "")
	m := openManager(t, baseConfig(newRoot(t), nil))
	id := newID(t)
	if got := m.LoginDir(id); !strings.HasPrefix(got, mine+string(filepath.Separator)) {
		t.Errorf("LoginDir %q, want under %s", got, mine)
	}

	// With the variable naming a missing directory, the same: not on disk.
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(t.TempDir(), "missing"))
	m = openManager(t, baseConfig(newRoot(t), nil))
	if got := m.LoginDir(id); !strings.HasPrefix(got, mine+string(filepath.Separator)) {
		t.Errorf("XDG_RUNTIME_DIR missing: LoginDir %q, want under %s", got, mine)
	}
}

// LoginDir is under the runtime root when there is one, else in the
// session directory; makeLoginDir makes it, its parents and its store
// subdirectories 0700.
func TestLoginDirMade0700(t *testing.T) {
	in, _ := core.LookupInjection(core.SurfaceOpencode, core.KindSubscription)
	m := openManager(t, baseConfig(newRoot(t), nil))
	id := newID(t)
	if got, want := m.LoginDir(id), filepath.Join(m.dir(id), "login"); m.loginRoot == "" && got != want {
		t.Errorf("LoginDir %q, want %q", got, want)
	}
	rd := t.TempDir()
	m.loginRoot = loginRoot("linux", rd, "node-a")
	dir := m.LoginDir(id)
	if want := filepath.Join(rd, "gaia", "node-a", "sessions", id.String()); dir != want {
		t.Fatalf("LoginDir %q, want %q", dir, want)
	}
	if err := makeLoginDir(dir, in); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(rd, "gaia"), filepath.Join(rd, "gaia", "node-a"), filepath.Dir(dir), dir,
		filepath.Join(dir, "data"), filepath.Join(dir, "config"), filepath.Join(dir, "state"), filepath.Join(dir, "cache")} {
		fi, err := os.Lstat(p)
		if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v %v", p, fi.Mode(), err)
		}
	}
	if err := makeLoginDir(dir, in); err == nil {
		t.Error("an existing login directory was made again")
	}
	// A parent open to others is refused.
	open := filepath.Join(t.TempDir(), "open")
	if err := os.Mkdir(open, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := makeLoginDir(filepath.Join(open, "x"), in); err == nil {
		t.Error("a login directory was made under a parent others can read")
	}
	env := loginEnv([]string{"PATH=/bin", "xdg_data_home=/old", "XDG_CACHE_HOME=/old"}, in, dir)
	want := []string{"PATH=/bin", "XDG_DATA_HOME=" + dir + "/data", "XDG_CONFIG_HOME=" + dir + "/config",
		"XDG_STATE_HOME=" + dir + "/state", "XDG_CACHE_HOME=" + dir + "/cache"}
	if len(env) != len(want) {
		t.Fatalf("loginEnv %q", env)
	}
	for i := range want {
		if env[i] != want[i] {
			t.Errorf("loginEnv[%d] = %q, want %q", i, env[i], want[i])
		}
	}
}
