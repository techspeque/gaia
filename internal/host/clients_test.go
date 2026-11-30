//go:build linux || darwin

package host

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/techspeque/gaia/internal/core"
	"github.com/techspeque/gaia/internal/node"
)

// clientsFixture is the recorded `gaia nodes clients -o json`.
const clientsFixture = "../../testdata/contract/gaia/api-v1/node-clients.json"

// nameRouter routes each node by name.
type nameRouter map[string]NodeSessions

func (r nameRouter) Route(n core.Node) (NodeSessions, error) {
	if ns, ok := r[n.Name]; ok {
		return ns, nil
	}
	return nil, errors.New("no route in this test")
}

// binDir makes a directory only this user may write, holding a fake
// program for each name: a file that is never run.
func binDir(t *testing.T, dir string, names ...string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// noRoute is the node API of a node too old to have core.NodeClientsPath.
func noRoute(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotFound)
	_ = json.NewEncoder(w).Encode(core.ErrorResponse{Error: core.NewError(core.CodeNotFound, "no such endpoint")})
}

// Every registered node is a row: two in-process nodes answer (one finds
// claude in a named directory, one in a default, over the node API), and
// an offline node, a node without the route and one that cannot report
// are unavailable. The command's answer is not an error.
func TestListClients(t *testing.T) {
	ctx := context.Background()
	s, c := newServer(t)
	register := func(name string) {
		t.Helper()
		req := registerReq(name)
		req.TailnetIdentity = "id-" + name
		if _, err := s.Register(ctx, req); err != nil {
			t.Fatal(err)
		}
	}
	register("node-off")
	c.add(24 * time.Hour)
	for _, n := range []string{"node-a", "node-b", "node-old", "node-fake"} {
		register(n)
	}

	uid := os.Getuid()
	empty := func() []string { return []string{"PATH=" + t.TempDir()} }

	named := binDir(t, filepath.Join(t.TempDir(), "named"), "claude")
	spA, err := node.NewSessionPath([]string{named}, t.TempDir(), uid)
	if err != nil {
		t.Fatal(err)
	}
	a := &node.LocalSessions{WorkDir: t.TempDir(), Env: empty, SessionPath: spA}

	homeB := t.TempDir()
	defB := binDir(t, filepath.Join(homeB, ".local", "bin"), "claude")
	// A default open to the group: left out, and reported.
	skipB := binDir(t, filepath.Join(homeB, ".opencode", "bin"), "opencode")
	if err := os.Chmod(skipB, 0o775); err != nil {
		t.Fatal(err)
	}
	spB, err := node.NewSessionPath(nil, homeB, uid)
	if err != nil {
		t.Fatal(err)
	}
	envB := empty()
	b := &node.LocalSessions{WorkDir: t.TempDir(), Env: func() []string { return envB }, SessionPath: spB}
	admit := func(context.Context, string) error { return nil }
	srvB := httptest.NewServer(node.SessionHandler(b, nil, admit, nil))
	defer srvB.Close()
	srvOld := httptest.NewServer(http.HandlerFunc(noRoute))
	defer srvOld.Close()

	s.opts.Nodes = nameRouter{
		"node-a":    a,
		"node-b":    &node.SessionClient{HTTP: srvB.Client(), BaseURL: srvB.URL},
		"node-old":  &node.SessionClient{HTTP: srvOld.Client(), BaseURL: srvOld.URL},
		"node-fake": &fakeNode{},
	}

	code, body := send(t, s.Handler(), "", http.MethodGet, core.ClientsPath, nil)
	if code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", core.ClientsPath, code, body)
	}
	var l core.ListNodeClientsResponse
	if err := json.Unmarshal(body, &l); err != nil {
		t.Fatal(err)
	}
	rows := map[string]core.NodeClients{}
	for _, r := range l.Nodes {
		rows[r.Node] = r
	}
	if len(rows) != 5 {
		t.Fatalf("rows %+v, want one per node", l.Nodes)
	}

	claude := func(r core.NodeClients) core.NodeClient {
		for _, c := range r.Clients {
			if c.Client == "claude" {
				return c
			}
		}
		t.Fatalf("%s has no claude row: %+v", r.Node, r)
		return core.NodeClient{}
	}
	if r := rows["node-a"]; r.State != core.ClientsAvailable || claude(r).FoundBy != core.FoundNamed ||
		claude(r).Path != filepath.Join(named, "claude") {
		t.Errorf("node-a: %+v", r)
	}
	rb := rows["node-b"]
	if rb.State != core.ClientsAvailable || claude(rb).FoundBy != core.FoundDefault || claude(rb).Path != filepath.Join(defB, "claude") {
		t.Errorf("node-b: %+v", rb)
	}
	for _, c := range rb.Clients {
		if c.Client == "opencode" {
			want := []string{strings.TrimPrefix(envB[0], "PATH="), defB}
			if c.Found || !slices.Equal(c.Searched, want) {
				t.Errorf("node-b opencode: %+v, want not found, searched %q", c, want)
			}
		}
	}
	if len(rb.Skipped) != 1 || rb.Skipped[0].Dir != skipB || !strings.Contains(rb.Skipped[0].Reason, "writable by group or others") {
		t.Errorf("node-b skipped: %+v, want %s", rb.Skipped, skipB)
	}
	if ra := rows["node-a"]; ra.Skipped == nil || len(ra.Skipped) != 0 {
		t.Errorf("node-a skipped: %+v, want none", ra.Skipped)
	}
	for name, want := range map[string]string{
		"node-off":  "is offline",
		"node-old":  "too old to report its clients",
		"node-fake": "cannot report its clients",
	} {
		r := rows[name]
		if r.State != core.ClientsUnavailable || !strings.Contains(r.Reason, want) || r.Clients == nil || len(r.Clients) != 0 ||
			r.Skipped == nil || len(r.Skipped) != 0 {
			t.Errorf("%s: %+v, want unavailable saying %q", name, r, want)
		}
	}

	// The answer has the fixture's shape: the same keys, row and client.
	fixture, err := os.ReadFile(clientsFixture)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := keysOf(t, body), keysOf(t, fixture); !reflect.DeepEqual(got, want) {
		t.Errorf("keys %v, fixture %v", got, want)
	}
}

// keysOf is the set of object keys, by depth path, in a JSON document.
func keysOf(t *testing.T, b []byte) []string {
	t.Helper()
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	set := map[string]bool{}
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, e := range x {
				set[prefix+"."+k] = true
				walk(prefix+"."+k, e)
			}
		case []any:
			for _, e := range x {
				walk(prefix+"[]", e)
			}
		}
	}
	walk("", v)
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
