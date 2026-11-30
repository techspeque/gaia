package node

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/techspeque/gaia/internal/core"
)

// The words a --session-path value may be instead of a directory.
const (
	// SessionPathNone leaves the defaults (DefaultSessionPathDirs) out. It
	// may be combined with named directories.
	SessionPathNone = "none"
	// SessionPathDefault is refused: the defaults are there unless
	// SessionPathNone says otherwise.
	SessionPathDefault = "default"
)

// DefaultSessionPathDirs are the directories, under the node user's home,
// the agent clients' own installers put them in: claude's ~/.local/bin and
// opencode's ~/.opencode/bin. A service's PATH has neither.
func DefaultSessionPathDirs(home string) []string {
	return []string{filepath.Join(home, ".local", "bin"), filepath.Join(home, ".opencode", "bin")}
}

// SessionPath is how a node builds every session's PATH, in this order:
// the named directories (--session-path DIR, in the order given), then
// the PATH of the node's own environment unchanged, then the defaults
// (DefaultSessionPathDirs) unless SessionPathNone left them out. A named
// directory wins over a system one, and a default never does. Each added
// directory is checked at every session start (CheckSessionPathDir). The
// zero value adds nothing.
type SessionPath struct {
	named    []string
	defaults []string
	uid      int
}

// NewSessionPath builds the SessionPath of the --session-path values
// (DIR or SessionPathNone) for the user uid with home directory home. A
// named DIR must be absolute and pass CheckSessionPathDir now; the error
// says which value failed and why. SessionPathDefault is refused.
func NewSessionPath(values []string, home string, uid int) (*SessionPath, error) {
	sp := &SessionPath{uid: uid}
	none := false
	for _, v := range values {
		switch {
		case v == SessionPathNone:
			none = true
		case v == SessionPathDefault:
			return nil, fmt.Errorf("--session-path %s is removed: the defaults (~/.local/bin, ~/.opencode/bin) come after the node's PATH unless --session-path %s leaves them out",
				SessionPathDefault, SessionPathNone)
		case !filepath.IsAbs(v):
			return nil, fmt.Errorf("--session-path %q: name an absolute directory or %s", v, SessionPathNone)
		default:
			d := filepath.Clean(v)
			if err := CheckSessionPathDir(d, uid); err != nil {
				return nil, fmt.Errorf("--session-path %s: %w", d, err)
			}
			if !slices.Contains(sp.named, d) {
				sp.named = append(sp.named, d)
			}
		}
	}
	if !none {
		for _, d := range DefaultSessionPathDirs(home) {
			if !slices.Contains(sp.named, d) {
				sp.defaults = append(sp.defaults, d)
			}
		}
	}
	return sp, nil
}

// CheckSessionPathDir refuses dir unless it exists, is a directory (a
// symbolic link to one is followed), is owned by uid and is not writable
// by group or others: no other user may put a program a session runs.
func CheckSessionPathDir(dir string, uid int) error {
	fi, err := os.Stat(dir)
	switch {
	case os.IsNotExist(err):
		return fmt.Errorf("%s does not exist", dir)
	case err != nil:
		return err
	case !fi.IsDir():
		return fmt.Errorf("%s is not a directory", dir)
	}
	owner, err := fileOwner(fi)
	if err != nil {
		return fmt.Errorf("%s: %w", dir, err)
	}
	if owner != uid {
		return fmt.Errorf("%s is owned by uid %d, not the node's user (uid %d)", dir, owner, uid)
	}
	if perm := fi.Mode().Perm(); perm&0o022 != 0 {
		return fmt.Errorf("%s has mode %04o, writable by group or others (chmod go-w)", dir, perm)
	}
	return nil
}

// Dirs checks every directory now and returns the named ones, which go
// before the node's PATH, and the defaults, which go after it, each in
// order. A default directory that fails is left out; a named one that
// fails is a *core.Error with reason start_failed saying why.
func (s *SessionPath) Dirs() (named, defaults []string, err error) {
	if s == nil {
		return nil, nil, nil
	}
	for _, d := range s.named {
		if err := CheckSessionPathDir(d, s.uid); err != nil {
			return nil, nil, (&core.Error{
				Code:    core.CodeUnavailable,
				Message: fmt.Sprintf("the node's --session-path %s is refused: %v", d, err),
				Details: map[string]string{"path": d},
			}).WithReason(core.ExitStartFailed)
		}
		named = append(named, d)
	}
	for _, d := range s.defaults {
		if CheckSessionPathDir(d, s.uid) == nil {
			defaults = append(defaults, d)
		}
	}
	return named, defaults, nil
}

// envPath is the value of the last PATH in env.
func envPath(env []string) string {
	for i := len(env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(env[i], "PATH="); ok {
			return v
		}
	}
	return ""
}

// withSessionPath returns env with its PATH made of named, then the
// directories PATH has, then defaults; a directory already earlier in the
// list is not repeated. PATH is set when env has none and there is a
// directory to add. env itself is not changed.
func withSessionPath(env, named, defaults []string) []string {
	if len(named) == 0 && len(defaults) == 0 {
		return env
	}
	at := -1
	for i := len(env) - 1; i >= 0; i-- {
		if strings.HasPrefix(env[i], "PATH=") {
			at = i
			break
		}
	}
	var have []string
	if at >= 0 {
		if v := strings.TrimPrefix(env[at], "PATH="); v != "" {
			have = filepath.SplitList(v)
		}
	}
	var list []string
	for _, part := range [][]string{named, have, defaults} {
		for _, d := range part {
			if !slices.Contains(list, d) {
				list = append(list, d)
			}
		}
	}
	out := slices.Clone(env)
	kv := "PATH=" + strings.Join(list, string(os.PathListSeparator))
	if at >= 0 {
		out[at] = kv
	} else {
		out = append(out, kv)
	}
	return out
}

// pathDirs is the PATH list pathList as a search goes through it, in
// order: an empty entry is the working directory, and a relative one is
// resolved against workDir.
func pathDirs(pathList, workDir string) []string {
	if pathList == "" {
		return nil
	}
	dirs := filepath.SplitList(pathList)
	for i, d := range dirs {
		if d == "" {
			d = "."
		}
		if !filepath.IsAbs(d) {
			d = filepath.Join(workDir, d)
		}
		dirs[i] = d
	}
	return dirs
}

// searchedPath says, for a "not found" error, which directories of the
// PATH list pathList were searched, in order, relative ones resolved
// against workDir.
func searchedPath(pathList, workDir string) string {
	if pathList == "" {
		return "the session has no PATH"
	}
	return "searched " + strings.Join(pathDirs(pathList, workDir), ", ")
}
