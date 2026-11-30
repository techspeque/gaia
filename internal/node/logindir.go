package node

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/techspeque/gaia/internal/core"
)

// The life of a session's private login directory (ADR-0003 rules 2 and
// 8): made and filled by the client's import before the supervisor starts
// (importLogin); at the session's end exported by the client and returned
// to the host (returnLogin); removed once the host has acknowledged the
// return (loginSettled). Until then the session's end is not reported and
// a stop is not answered, so the host ends the loan only with the login in
// hand. The record notes each step; a new daemon continues from it.

// importLogin makes the session's private login directory and has the
// client import the lent login into it, the login on its standard input
// and never in an argument or a file Gaia writes. The client runs in the
// session's environment, spec.Env. A failure is reason profile_rejected;
// the directory then goes with the session's end.
func (m *Manager) importLogin(ctx context.Context, rec *record, in core.Injection, spec StartSpec) error {
	dir := rec.Login.Dir
	refuse := func(msg string) error {
		return (&core.Error{Code: core.CodeInvalidArgument, Message: msg}).WithReason(core.ExitProfileRejected)
	}
	if err := makeLoginDir(dir, in); err != nil {
		m.log.Warn("cannot make the session's private login directory", "session", spec.ID.String(), "err", err)
		return refuse("the session's private login directory could not be made: " + err.Error())
	}
	if _, err := runClient(ctx, rec.Login.Client, in.ImportArgv, spec.Env, dir, []byte(spec.Login.Secret.Reveal())); err != nil {
		m.log.Warn("the client did not take the lent login", "session", spec.ID.String(), "err", err)
		return refuse("the client could not take the lent login: " + err.Error())
	}
	m.mu.Lock()
	rec.Login.Step = loginImported
	if err := writeRecord(m.dir(spec.ID), rec); err != nil {
		m.log.Error("cannot persist the session record", "session", spec.ID.String(), "err", err)
	}
	m.mu.Unlock()
	hook("imported")
	return nil
}

// endLogin settles the login directory of an ended session: one already
// returned is removed (again: a daemon may have died between the
// acknowledgement and the removal); one whose session ran is exported and
// returned (startReturn); one whose session never ran held a login no
// client used, and is removed with nothing to return. Callers hold mu.
func (m *Manager) endLogin(rec *record) {
	switch {
	case !rec.Login.pending():
		if err := os.RemoveAll(rec.Login.Dir); err != nil {
			m.log.Warn("cannot remove a returned session's private login directory", "session", rec.SessionID.String(), "err", err)
		}
	case rec.Login.Ran:
		m.startReturn(rec)
	default:
		m.loginSettled(rec)
	}
}

// loginSettled removes the session's login directory and records the
// login as returned: the session's end may now be reported. A directory
// that cannot be removed is logged, and removed by the next manager.
// Callers hold mu.
func (m *Manager) loginSettled(rec *record) {
	id := rec.SessionID
	if err := os.RemoveAll(rec.Login.Dir); err != nil {
		m.log.Error("cannot remove the session's private login directory", "session", id.String(), "err", err)
	}
	rec.Login.Step = loginReturned
	if err := writeRecord(m.dir(id), rec); err != nil {
		m.log.Error("cannot persist the session record", "session", id.String(), "err", err)
	}
	if ch := m.loginWait[id]; ch != nil {
		close(ch)
		delete(m.loginWait, id)
	}
	select {
	case m.kick <- struct{}{}:
	default:
	}
}

// waitLogin waits until the session's login, if any, is returned, or ctx
// is done.
func (m *Manager) waitLogin(ctx context.Context, id core.SessionID) {
	m.mu.Lock()
	rec := m.recs[id]
	if rec == nil || !rec.Login.pending() {
		m.mu.Unlock()
		return
	}
	ch := m.loginWait[id]
	if ch == nil {
		ch = make(chan struct{})
		m.loginWait[id] = ch
	}
	m.mu.Unlock()
	select {
	case <-ch:
	case <-ctx.Done():
	}
}

// startReturn runs the export and return of an ended session's login in
// the background, once. Callers hold mu.
func (m *Manager) startReturn(rec *record) {
	id := rec.SessionID
	if m.returning[id] || m.ctx.Err() != nil {
		return
	}
	m.returning[id] = true
	m.wg.Go(func() {
		defer func() {
			m.mu.Lock()
			delete(m.returning, id)
			m.mu.Unlock()
		}()
		m.returnLogin(id)
	})
}

// returnLogin exports an ended session's login from its private directory
// and returns it to the host, trying again with backoff until the host
// has it or refuses it; then it removes the directory. A failed export
// returns no login: the host keeps the one it lent. A daemon closing
// meanwhile leaves the directory, for the next daemon to export again.
func (m *Manager) returnLogin(id core.SessionID) {
	m.mu.Lock()
	rec := m.recs[id]
	if rec == nil || !rec.Login.pending() {
		m.mu.Unlock()
		return
	}
	lr := *rec.Login
	m.mu.Unlock()

	req := core.LoginReturnRequest{}
	in, ok := core.LookupInjection(lr.Surface, core.KindSubscription)
	if ok && in.DirectoryForm() {
		hook("exporting")
		out, err := runClient(m.ctx, lr.Client, in.ExportArgv, loginEnv(m.clientEnv(), in, lr.Dir), lr.Dir, nil)
		if m.ctx.Err() != nil {
			return
		}
		if err == nil && len(bytes.TrimSpace(out)) == 0 {
			err = errors.New("it printed nothing")
		}
		if err != nil {
			m.log.Warn("the session's login could not be exported; the host keeps the login it lent",
				"session", id.String(), "err", err)
		} else {
			raw := string(out)
			if m.cfg.Registrar != nil {
				for _, v := range core.SecretsOf(raw) {
					m.cfg.Registrar.Register(v)
				}
			}
			req = core.LoginReturnRequest{Exported: true, Secret: core.NewSecretPayload(core.NewSecret(raw))}
		}
		m.mu.Lock()
		if rec.Login.pending() {
			rec.Login.Step = loginExported
			if err := writeRecord(m.dir(id), rec); err != nil {
				m.log.Error("cannot persist the session record", "session", id.String(), "err", err)
			}
		}
		m.mu.Unlock()
		hook("exported")
	} else {
		m.log.Warn("no way to export this session's login; the host keeps the login it lent",
			"session", id.String(), "surface", string(lr.Surface))
	}

	backoff := m.cfg.MinBackoff
	for {
		var err error = core.NewError(core.CodeUnavailable, "this node has no host to return the login to")
		if m.returner != nil {
			_, err = m.returner.ReturnLogin(m.ctx, id, req)
		}
		if m.ctx.Err() != nil {
			return
		}
		if err == nil {
			break
		}
		if finalRefusal(err) || errors.Is(err, core.NewError(core.CodeForbidden, "")) {
			m.log.Warn("the host refused the session's login; dropped", "session", id.String(), "err", err)
			break
		}
		m.log.Warn("returning the session's login to the host failed; will retry", "session", id.String(), "err", err)
		if !sleep(m.ctx, backoff) {
			return
		}
		backoff = min(2*backoff, m.cfg.MaxBackoff)
	}
	hook("return-acknowledged")
	m.mu.Lock()
	m.loginSettled(rec)
	m.mu.Unlock()
	m.log.Info("session login returned", "session", id.String(), "exported", req.Exported)
	hook("returned")
}

// clientEnv is the base environment of a login export: the node user's,
// without the variables a profile session never inherits.
func (m *Manager) clientEnv() []string {
	base := os.Environ()
	if m.cfg.ClientEnv != nil {
		base = m.cfg.ClientEnv()
	}
	out := make([]string, 0, len(base))
	for _, kv := range base {
		name, _, _ := strings.Cut(kv, "=")
		if !core.IsSessionRemovedEnvVar(name) {
			out = append(out, kv)
		}
	}
	return out
}

// loginDirName is a session's private login directory in its session
// directory, where the OS offers no memory-backed one.
const loginDirName = "login"

// loginRoot is the directory under which the private login directories of
// a node's sessions are made, or "" when they go in the session
// directories: on Linux, the user runtime directory runtimeDir
// (memory-backed, the user's own) when it is an absolute path to a
// directory, under gaia/<node>/sessions; anywhere else, or without one, ""
// (Manager.LoginDir).
func loginRoot(goos, runtimeDir, node string) string {
	if goos != "linux" || runtimeDir == "" || !filepath.IsAbs(runtimeDir) {
		return ""
	}
	if fi, err := os.Stat(runtimeDir); err != nil || !fi.IsDir() {
		return ""
	}
	if node == "" {
		node = "node"
	}
	return filepath.Join(runtimeDir, "gaia", node, "sessions")
}

// runUserRoot is where systemd-logind makes each user's runtime directory,
// /run/user/<uid>: memory-backed, the user's own. Replaced in tests.
var runUserRoot = "/run/user"

// runtimeDir is the user runtime directory for login directories: xdg
// ($XDG_RUNTIME_DIR) when it is an absolute path to a directory; else, on
// Linux, <runUser>/<uid> when it is a directory owned by uid and closed to
// group and others, as systemd-logind makes it, even with the variable
// unset (a service installed from a shell without it) or naming a missing
// directory, a file or a relative path; else "".
func runtimeDir(goos, xdg, runUser string, uid int) string {
	if xdg != "" && filepath.IsAbs(xdg) {
		if fi, err := os.Stat(xdg); err == nil && fi.IsDir() {
			return xdg
		}
	}
	if goos != "linux" || runUser == "" {
		return ""
	}
	d := filepath.Join(runUser, strconv.Itoa(uid))
	fi, err := os.Lstat(d)
	if err != nil || !fi.IsDir() || fi.Mode().Perm()&0o077 != 0 {
		return ""
	}
	if owner, err := fileOwner(fi); err != nil || owner != uid {
		return ""
	}
	return d
}

// LoginDir is the private directory of the session with id into which a
// subscription login is imported for a client that keeps its login in a
// store of its own (core.Injection.DirectoryForm): under the user runtime
// directory on Linux when there is one, else in the session directory. It
// is made 0700 before the import and removed once the host has
// acknowledged the login's return (ADR-0003 rules 2 and 8). A session's
// record names the directory it was given, so a later daemon finds it
// whatever its own environment.
func (m *Manager) LoginDir(id core.SessionID) string {
	if m.loginRoot != "" {
		return filepath.Join(m.loginRoot, id.String())
	}
	return filepath.Join(m.dir(id), loginDirName)
}

// makeLoginDir creates dir at 0700, its parent private too, and in it each
// store subdirectory in names, at 0700.
func makeLoginDir(dir string, in core.Injection) error {
	if err := ensurePrivateDir(filepath.Dir(dir)); err != nil {
		return fmt.Errorf("the private login directory's parent: %w", err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return fmt.Errorf("creating the private login directory: %w", err)
	}
	for _, v := range in.StoreDirVars {
		if err := os.Mkdir(filepath.Join(dir, core.StoreDirName(v)), 0o700); err != nil {
			return fmt.Errorf("creating the private login directory: %w", err)
		}
	}
	return nil
}

// loginEnv returns env with each of in's store-directory variables set to
// its subdirectory of dir; a value env had for one, in any case, is
// dropped.
func loginEnv(env []string, in core.Injection, dir string) []string {
	out := make([]string, 0, len(env)+len(in.StoreDirVars))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if !isStoreDirVar(in, name) {
			out = append(out, kv)
		}
	}
	for _, v := range in.StoreDirVars {
		out = append(out, v+"="+filepath.Join(dir, core.StoreDirName(v)))
	}
	return out
}

func isStoreDirVar(in core.Injection, name string) bool {
	for _, v := range in.StoreDirVars {
		if strings.EqualFold(v, name) {
			return true
		}
	}
	return false
}
