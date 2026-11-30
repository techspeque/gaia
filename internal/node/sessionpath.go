package node

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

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

	// Log, when set, takes one line each time the set of default
	// directories left out changes, the first check included: a warning
	// naming each and why, or a note that none is any more.
	Log *slog.Logger

	mu      sync.Mutex
	checked bool
	skipped []core.SkippedDir // as last reported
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
	named, defaults, _, err = s.check()
	return named, defaults, err
}

// check is Dirs, also returning the default directories that exist but
// were left out, and why (a missing one is not listed: the client is
// simply not installed there). It reports a change of that set to Log.
func (s *SessionPath) check() (named, defaults []string, skipped []core.SkippedDir, err error) {
	if s == nil {
		return nil, nil, nil, nil
	}
	for _, d := range s.named {
		if err := CheckSessionPathDir(d, s.uid); err != nil {
			return nil, nil, nil, (&core.Error{
				Code:    core.CodeUnavailable,
				Message: fmt.Sprintf("the node's --session-path %s is refused: %v", d, err),
				Details: map[string]string{"path": d},
			}).WithReason(core.ExitStartFailed)
		}
		named = append(named, d)
	}
	for _, d := range s.defaults {
		err := CheckSessionPathDir(d, s.uid)
		if err == nil {
			defaults = append(defaults, d)
			continue
		}
		if _, serr := os.Lstat(d); errors.Is(serr, fs.ErrNotExist) {
			continue
		}
		skipped = append(skipped, core.SkippedDir{Dir: d, Reason: err.Error()})
	}
	s.report(skipped)
	return named, defaults, skipped, nil
}

// Skipped checks the default directories now and returns those left out,
// and why. It reports a change to Log, so a daemon calls it once at start.
func (s *SessionPath) Skipped() []core.SkippedDir {
	_, _, skipped, _ := s.check()
	return skipped
}

// report logs skipped when it differs from what was last reported: one
// warning when any directory is left out, one note when none is any more.
func (s *SessionPath) report(skipped []core.SkippedDir) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.checked && slices.Equal(s.skipped, skipped) {
		return
	}
	first := !s.checked
	s.checked, s.skipped = true, slices.Clone(skipped)
	if s.Log == nil || (first && len(skipped) == 0) {
		return
	}
	if len(skipped) == 0 {
		s.Log.Info("no default session-path directory is left out of the session's PATH now")
		return
	}
	s.Log.Warn("default session-path directories left out of the session's PATH",
		"skipped", skippedText(skipped))
}

// skippedText is skipped as one line: each directory with why.
func skippedText(skipped []core.SkippedDir) string {
	parts := make([]string, len(skipped))
	for i, d := range skipped {
		parts[i] = d.Reason
	}
	return strings.Join(parts, "; ")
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

// notInPath is the text of every error saying a program is not on the
// session's PATH (resolveClient here, lookPath in internal/supervise).
const notInPath = "not found in the session's PATH"

// withSkipped adds to a start error saying the program is not on the
// session's PATH the default directories that were left out of it, and
// why; any other error, or none left out, is returned as it is.
func withSkipped(err error, skipped []core.SkippedDir) error {
	ce, ok := err.(*core.Error)
	if len(skipped) == 0 || !ok || !strings.Contains(ce.Message, notInPath) {
		return err
	}
	out := *ce
	out.Message += "; left out of the session's PATH: " + skippedText(skipped)
	return &out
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
