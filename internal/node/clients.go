package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"time"

	"github.com/techspeque/gaia/internal/core"
)

// pathParts are the three parts of a session's PATH, as searched: the
// named directories, the node's own PATH (resolved as a search does) and
// the defaults.
type pathParts struct {
	named, system, defaults []string
	// skipped are the default directories left out, and why.
	skipped []core.SkippedDir
}

// foundBy says which part holds dir; a directory in two parts is in the
// earlier one, as the session's PATH lists it only there.
func (p pathParts) foundBy(dir string) core.FoundBy {
	dir = filepath.Clean(dir)
	in := func(list []string) bool {
		return slices.ContainsFunc(list, func(d string) bool { return filepath.Clean(d) == dir })
	}
	switch {
	case in(p.named):
		return core.FoundNamed
	case in(p.system):
		return core.FoundPath
	case in(p.defaults):
		return core.FoundDefault
	}
	return core.FoundPath
}

// sessionEnv is the environment a session started now gets before its
// profile: Env, with the PATH SessionPath builds. A named directory that
// fails its check is the *core.Error SessionPath.Dirs returns.
func (l *LocalSessions) sessionEnv() ([]string, pathParts, error) {
	var env []string
	if l.Env != nil {
		env = l.Env()
	}
	named, defaults, skipped, err := l.SessionPath.check()
	if err != nil {
		return nil, pathParts{}, err
	}
	parts := pathParts{named: named, system: pathDirs(envPath(env), l.WorkDir), defaults: defaults, skipped: skipped}
	return withSessionPath(env, named, defaults), parts, nil
}

// Clients reports, for the client of every surface (core.Surfaces), the
// program a session started now would run and which part of its PATH
// holds it, or, when none does, every directory searched; and the default
// directories left out of the PATH, and why. It resolves as a session
// start does (resolveClient, in sessionEnv's environment), and starts
// nothing and reads no credential.
func (l *LocalSessions) Clients(context.Context) (core.NodeClientsResponse, error) {
	env, parts, err := l.sessionEnv()
	if err != nil {
		return core.NodeClientsResponse{}, err
	}
	out := make([]core.NodeClient, 0, len(core.Surfaces))
	for _, s := range core.Surfaces {
		c := core.NodeClient{Client: s.Client, Searched: []string{}}
		if p, err := resolveClient(s.Client, env, l.WorkDir); err == nil {
			c.Found, c.Path, c.FoundBy = true, p, parts.foundBy(filepath.Dir(p))
		} else if dirs := pathDirs(envPath(env), l.WorkDir); dirs != nil {
			c.Searched = dirs
		}
		out = append(out, c)
	}
	skipped := parts.skipped
	if skipped == nil {
		skipped = []core.SkippedDir{}
	}
	return core.NodeClientsResponse{Clients: out, Skipped: skipped}, nil
}

// clientsHandler serves core.NodeClientsPath on the node API.
func clientsHandler(s *LocalSessions, log *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		res, err := s.Clients(r.Context())
		if err != nil {
			writeNodeError(w, err, log)
			return
		}
		writeJSON(w, http.StatusOK, res)
	}
}

// Clients asks the node where it finds every client. A node too old to
// serve core.NodeClientsPath is a *core.Error with code not_found; one
// too old to report skipped directories answers none.
func (c *SessionClient) Clients(ctx context.Context) (core.NodeClientsResponse, error) {
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = clientsTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var none core.NodeClientsResponse
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+core.NodeClientsPath, nil)
	if err != nil {
		return none, err
	}
	hres, err := c.do(req)
	if err != nil {
		return none, err
	}
	defer hres.Body.Close()
	if hres.StatusCode != http.StatusOK {
		return none, responseError(hres, core.NodeClientsPath)
	}
	b, err := io.ReadAll(io.LimitReader(hres.Body, maxResponse))
	if err != nil {
		return none, fmt.Errorf("reading the node's answer to %s: %w", core.NodeClientsPath, err)
	}
	var res core.NodeClientsResponse
	if err := json.Unmarshal(b, &res); err != nil {
		return none, fmt.Errorf("the node's answer to %s is not valid: %w", core.NodeClientsPath, err)
	}
	if res.Clients == nil {
		return none, errors.New("the node's answer has no clients")
	}
	if res.Skipped == nil {
		res.Skipped = []core.SkippedDir{}
	}
	return res, nil
}

// clientsTimeout bounds a node's answer to Clients. It is half the CLI's
// 10-second request timeout, which starts earlier and encloses it, so a
// node that never answers is an unavailable row before `gaia nodes
// clients` itself gives up.
const clientsTimeout = 5 * time.Second
