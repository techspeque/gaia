//go:build linux || darwin

package node

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/techspeque/gaia/internal/core"
)

// clientsOf returns the entry of client in cs.
func clientsOf(t *testing.T, res core.NodeClientsResponse, client string) core.NodeClient {
	t.Helper()
	for _, c := range res.Clients {
		if c.Client == client {
			return c
		}
	}
	t.Fatalf("no entry for %s in %+v", client, res.Clients)
	return core.NodeClient{}
}

// Clients finds every surface's client as a session start would, says
// which part of the PATH holds it, and lists what was searched otherwise.
// The clients are fake files; none is run.
func TestLocalClients(t *testing.T) {
	uid := os.Getuid()
	home := t.TempDir()
	def := mkdirMode(t, filepath.Join(home, ".local", "bin"), 0o755)
	named := mkdirMode(t, filepath.Join(t.TempDir(), "named"), 0o755)
	system := mkdirMode(t, filepath.Join(t.TempDir(), "system"), 0o755)
	wd := t.TempDir()
	env := func() []string { return []string{"A=1", "PATH=" + system} }

	sp, err := NewSessionPath([]string{named}, home, uid)
	if err != nil {
		t.Fatal(err)
	}
	l := &LocalSessions{WorkDir: wd, Env: env, SessionPath: sp}

	// Nowhere: not found, with the whole searched list in order.
	cs, err := l.Clients(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	// A missing default (~/.opencode/bin here) is not reported skipped.
	if len(cs.Clients) != len(core.Surfaces) || cs.Skipped == nil || len(cs.Skipped) != 0 {
		t.Fatalf("%+v: want one entry per surface and nothing skipped", cs)
	}
	for i, s := range core.Surfaces {
		c := cs.Clients[i]
		if c.Client != s.Client || c.Found || c.Path != "" || c.FoundBy != "" ||
			!slices.Equal(c.Searched, []string{named, system, def}) {
			t.Errorf("%s nowhere: %+v", s.Client, c)
		}
	}

	// In a default; then also in the system PATH; then also named.
	for _, step := range []struct {
		dir string
		by  core.FoundBy
	}{{def, core.FoundDefault}, {system, core.FoundPath}, {named, core.FoundNamed}} {
		p := copyAgent(t, step.dir, "claude")
		cs, err := l.Clients(ctxT(t))
		if err != nil {
			t.Fatal(err)
		}
		c := clientsOf(t, cs, "claude")
		if !c.Found || c.Path != p || c.FoundBy != step.by || len(c.Searched) != 0 || c.Searched == nil {
			t.Errorf("claude in %s: %+v, want %s by %s", step.dir, c, p, step.by)
		}
		if oc := clientsOf(t, cs, "opencode"); oc.Found {
			t.Errorf("opencode found: %+v", oc)
		}
	}

	// none: the default is not searched.
	none, err := NewSessionPath([]string{SessionPathNone}, home, uid)
	if err != nil {
		t.Fatal(err)
	}
	copyAgent(t, def, "opencode")
	l.SessionPath = none
	cs, err = l.Clients(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	if oc := clientsOf(t, cs, "opencode"); oc.Found || !slices.Equal(oc.Searched, []string{system}) {
		t.Errorf("opencode only in a default, with none: %+v", oc)
	}

	// A named directory gone bad: the same refusal a start gets.
	l.SessionPath = sp
	mkdirMode(t, named, 0o775)
	_, err = l.Clients(ctxT(t))
	var ce *core.Error
	if !errors.As(err, &ce) || !strings.Contains(ce.Message, "writable by group or others") {
		t.Errorf("bad named directory: %v", err)
	}
}

// The node API serves Clients to the host; a node without the route
// answers not_found.
func TestClientsOverNodeAPI(t *testing.T) {
	home := t.TempDir()
	def := mkdirMode(t, filepath.Join(home, ".opencode", "bin"), 0o755)
	p := copyAgent(t, def, "opencode")
	sp, err := NewSessionPath(nil, home, os.Getuid())
	if err != nil {
		t.Fatal(err)
	}
	l := &LocalSessions{WorkDir: t.TempDir(), SessionPath: sp, Env: func() []string { return []string{"PATH=/nonexistent"} }}
	srv := httptest.NewServer(SessionHandler(l, nil, admitAll, nil))
	defer srv.Close()
	c := &SessionClient{HTTP: srv.Client(), BaseURL: srv.URL}
	cs, err := c.Clients(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	if oc := clientsOf(t, cs, "opencode"); !oc.Found || oc.Path != p || oc.FoundBy != core.FoundDefault {
		t.Errorf("opencode: %+v", oc)
	}
	if cs.Skipped == nil || len(cs.Skipped) != 0 {
		t.Errorf("skipped with every default usable or missing: %+v", cs.Skipped)
	}

	// A default open to the group is reported, with why, over the API.
	local := mkdirMode(t, filepath.Join(home, ".local", "bin"), 0o775)
	if cs, err = c.Clients(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	if len(cs.Skipped) != 1 || cs.Skipped[0].Dir != local || !strings.Contains(cs.Skipped[0].Reason, "writable by group or others") {
		t.Errorf("skipped: %+v, want %s writable by group", cs.Skipped, local)
	}

	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, core.NewError(core.CodeNotFound, "no such endpoint"))
	}))
	defer old.Close()
	_, err = (&SessionClient{HTTP: old.Client(), BaseURL: old.URL}).Clients(ctxT(t))
	if !errors.Is(err, core.NewError(core.CodeNotFound, "")) {
		t.Errorf("a node without the route: %v, want not_found", err)
	}
}
