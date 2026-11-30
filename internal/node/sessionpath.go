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
	// SessionPathDefault stands for DefaultSessionPathDirs, each added only
	// when it passes CheckSessionPathDir.
	SessionPathDefault = "default"
	// SessionPathNone, alone, adds no directory.
	SessionPathNone = "none"
)

// DefaultSessionPathDirs are the directories, under the node user's home,
// the agent clients' own installers put them in: claude's ~/.local/bin and
// opencode's ~/.opencode/bin. A service's PATH has neither.
func DefaultSessionPathDirs(home string) []string {
	return []string{filepath.Join(home, ".local", "bin"), filepath.Join(home, ".opencode", "bin")}
}

// pathDir is one directory of a SessionPath. A named one (the person gave
// it) refuses the session when it fails its check; a default one is left
// out.
type pathDir struct {
	dir   string
	named bool
}

// SessionPath is the directories a node appends to the end of every
// session's PATH, after the directories already on it, so a system
// directory wins over an added one. Each is checked at every session start
// (CheckSessionPathDir). The zero value adds nothing.
type SessionPath struct {
	dirs []pathDir
	uid  int
}

// NewSessionPath builds the SessionPath of the --session-path values
// (DIR, SessionPathDefault or SessionPathNone) for the user uid with home
// directory home. No value means SessionPathDefault. A named DIR must be
// absolute and pass CheckSessionPathDir now; the error says which value
// failed and why.
func NewSessionPath(values []string, home string, uid int) (*SessionPath, error) {
	sp := &SessionPath{uid: uid}
	if len(values) == 0 {
		values = []string{SessionPathDefault}
	}
	add := func(d pathDir) {
		for i, have := range sp.dirs {
			if have.dir == d.dir {
				sp.dirs[i].named = have.named || d.named
				return
			}
		}
		sp.dirs = append(sp.dirs, d)
	}
	for _, v := range values {
		switch {
		case v == SessionPathNone:
			if len(values) > 1 {
				return nil, fmt.Errorf("--session-path %s cannot be combined with another --session-path", SessionPathNone)
			}
		case v == SessionPathDefault:
			for _, d := range DefaultSessionPathDirs(home) {
				add(pathDir{dir: d})
			}
		case !filepath.IsAbs(v):
			return nil, fmt.Errorf("--session-path %q: name an absolute directory, %s or %s", v, SessionPathDefault, SessionPathNone)
		default:
			d := filepath.Clean(v)
			if err := CheckSessionPathDir(d, uid); err != nil {
				return nil, fmt.Errorf("--session-path %s: %w", d, err)
			}
			add(pathDir{dir: d, named: true})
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

// Dirs checks every directory now and returns those to add, in order. A
// default directory that fails is left out; a named one that fails is a
// *core.Error with reason start_failed saying why.
func (s *SessionPath) Dirs() ([]string, error) {
	if s == nil {
		return nil, nil
	}
	out := make([]string, 0, len(s.dirs))
	for _, d := range s.dirs {
		if err := CheckSessionPathDir(d.dir, s.uid); err != nil {
			if !d.named {
				continue
			}
			return nil, (&core.Error{
				Code:    core.CodeUnavailable,
				Message: fmt.Sprintf("the node's --session-path %s is refused: %v", d.dir, err),
				Details: map[string]string{"path": d.dir},
			}).WithReason(core.ExitStartFailed)
		}
		out = append(out, d.dir)
	}
	return out, nil
}

// withSessionPath returns env with dirs appended to the end of its PATH,
// each unless PATH has it already; PATH is set to dirs when env has none.
// env itself is not changed.
func withSessionPath(env, dirs []string) []string {
	if len(dirs) == 0 {
		return env
	}
	at := -1
	for i := len(env) - 1; i >= 0; i-- {
		if strings.HasPrefix(env[i], "PATH=") {
			at = i
			break
		}
	}
	var list []string
	if at >= 0 {
		if v := strings.TrimPrefix(env[at], "PATH="); v != "" {
			list = filepath.SplitList(v)
		}
	}
	for _, d := range dirs {
		if !slices.Contains(list, d) {
			list = append(list, d)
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

// searchedPath says, for a "not found" error, which directories of the
// PATH list pathList were searched, in order, relative ones resolved
// against workDir.
func searchedPath(pathList, workDir string) string {
	if pathList == "" {
		return "the session has no PATH"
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
	return "searched " + strings.Join(dirs, ", ")
}
