package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/techspeque/gaia/internal/core"
	"github.com/techspeque/gaia/internal/host"
	"github.com/techspeque/gaia/internal/node"
	"github.com/techspeque/gaia/internal/store"
)

// nodesFixture is the recorded `gaia nodes -o json`, relative to this package.
const nodesFixture = "../../../testdata/contract/gaia/api-v1/nodes.json"

func readFixture(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(nodesFixture)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestnodesFixtureRoundTrip proves the writer produces the recorded bytes:
// decoding the fixture and writing it again gives the fixture back, so a
// renamed, added or removed field, or a change of format, fails here.
func TestNodesFixtureRoundTrip(t *testing.T) {
	want := readFixture(t)
	var l core.ListNodesResponse
	dec := json.NewDecoder(bytes.NewReader(want))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&l); err != nil {
		t.Fatalf("fixture does not decode as core.ListNodesResponse: %v", err)
	}
	if len(l.Nodes) != 1 {
		t.Fatalf("fixture has %d nodes, want 1", len(l.Nodes))
	}
	var got bytes.Buffer
	if err := writeNodesJSON(&got, l); err != nil {
		t.Fatal(err)
	}
	if got.String() != string(want) {
		t.Errorf("gaia nodes -o json differs from the fixture\ngot:\n%s\nwant:\n%s", got.String(), want)
	}
}

// jsonKinds maps each key of a JSON object to the kind of its value.
func jsonKinds(t *testing.T, b []byte) map[string]string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for k, v := range m {
		out[k] = reflect.TypeOf(v).Kind().String()
	}
	return out
}

// TestnodesFixtureShape proves the fixture covers every field a core.Node
// encodes, with the same JSON types, so the fixture cannot drift from the
// type through omitempty or a zero value.
func TestNodesFixtureShape(t *testing.T) {
	var raw struct {
		Nodes []json.RawMessage `json:"nodes"`
	}
	if err := json.Unmarshal(readFixture(t), &raw); err != nil {
		t.Fatal(err)
	}
	if len(raw.Nodes) != 1 {
		t.Fatalf("fixture has %d nodes, want 1", len(raw.Nodes))
	}
	zero, err := json.Marshal(core.Node{ID: core.NewNodeID([16]byte{1})})
	if err != nil {
		t.Fatal(err)
	}
	want, got := jsonKinds(t, zero), jsonKinds(t, raw.Nodes[0])
	if !reflect.DeepEqual(got, want) {
		t.Errorf("fixture node fields %v, core.Node encodes %v", sortedPairs(got), sortedPairs(want))
	}
	var l core.ListNodesResponse
	if err := json.Unmarshal(readFixture(t), &l); err != nil {
		t.Fatal(err)
	}
	if _, err := core.ParseNodeID(l.Nodes[0].ID.String()); err != nil {
		t.Errorf("fixture id: %v", err)
	}
}

func sortedPairs(m map[string]string) []string {
	var out []string
	for k, v := range m {
		out = append(out, k+":"+v)
	}
	sort.Strings(out)
	return out
}

func TestNodesJSONEmpty(t *testing.T) {
	var b bytes.Buffer
	if err := writeNodesJSON(&b, core.ListNodesResponse{}); err != nil {
		t.Fatal(err)
	}
	if b.String() != "{\n  \"nodes\": []\n}\n" {
		t.Errorf("got %q", b.String())
	}
}

func TestNodesText(t *testing.T) {
	now := time.Date(2026, 11, 27, 14, 0, 0, 0, time.UTC)
	node := func(name, tailnetName string, state core.NodeState, seen time.Time) core.Node {
		return core.Node{Name: name, TailnetName: tailnetName, State: state, OS: "linux", Arch: "arm64",
			GaiaVersion: "0.1.0", LastSeen: seen}
	}
	l := core.ListNodesResponse{Nodes: []core.Node{
		node("gaia-studio", "", core.NodeOnline, now.Add(-12*time.Second)),
		node("gaia-build-box", "gaia-build-box-1", core.NodeOffline, now.Add(-2*24*time.Hour)),
	}}
	var b bytes.Buffer
	if err := writeNodesText(&b, l, now); err != nil {
		t.Fatal(err)
	}
	want := "" +
		"NAME            TAILNET NAME      STATE    OS/ARCH      VERSION  LAST SEEN\n" +
		"gaia-studio     -                 online   linux/arm64  0.1.0    12s ago\n" +
		"gaia-build-box  gaia-build-box-1  offline  linux/arm64  0.1.0    2026-11-25T14:00:00Z\n"
	if b.String() != want {
		t.Errorf("got:\n%s\nwant:\n%s", b.String(), want)
	}

	b.Reset()
	if err := writeNodesText(&b, core.ListNodesResponse{}, now); err != nil {
		t.Fatal(err)
	}
	if b.String() != "no nodes registered\n" {
		t.Errorf("empty: got %q", b.String())
	}
}

func TestAgo(t *testing.T) {
	now := time.Date(2026, 11, 27, 14, 0, 0, 0, time.UTC)
	cases := []struct {
		d    time.Duration
		want string
	}{
		{0, "just now"},
		{999 * time.Millisecond, "just now"},
		{time.Second, "1s ago"},
		{59 * time.Second, "59s ago"},
		{time.Minute, "1m ago"},
		{59*time.Minute + 59*time.Second, "59m ago"},
		{time.Hour, "1h ago"},
		{23 * time.Hour, "23h ago"},
		{24 * time.Hour, "2026-11-26T14:00:00Z"},
		{-time.Minute, "2026-11-27T14:01:00Z"},
	}
	for _, c := range cases {
		if got := ago(now, now.Add(-c.d)); got != c.want {
			t.Errorf("ago(%v) = %q, want %q", c.d, got, c.want)
		}
	}
}

// TestNodesUsage covers argument errors, which fail before any connection.
func TestNodesUsage(t *testing.T) {
	cases := [][]string{
		{"-o", "yaml"},
		{"--output=xml"},
		{"--bogus"},
		{"extra"},
		{"-o"},
	}
	for _, args := range cases {
		var out, errOut bytes.Buffer
		// No daemon exists at this directory; a usage error must not dial.
		c := &Client{Dir: t.TempDir()}
		code := Nodes(args, Env{Stdout: &out, Stderr: &errOut, Client: c})
		if code != int(core.ExitUsage) {
			t.Errorf("%q: exit %d, want %d; stderr %q", args, code, core.ExitUsage, errOut.String())
		}
		if !strings.Contains(errOut.String(), "usage: gaia nodes") {
			t.Errorf("%q: stderr %q lacks the usage", args, errOut.String())
		}
		if !strings.HasPrefix(errOut.String(), "gaia: ") {
			t.Errorf("%q: stderr %q does not start with %q", args, errOut.String(), "gaia: ")
		}
		if n := strings.Count(errOut.String(), "usage: gaia nodes"); n != 1 {
			t.Errorf("%q: stderr %q has the usage %d times, want 1", args, errOut.String(), n)
		}
		if out.Len() != 0 {
			t.Errorf("%q: stdout %q", args, out.String())
		}
	}
}

// clientsFixture is the recorded `gaia nodes clients -o json`.
const clientsFixture = "../../../testdata/contract/gaia/api-v1/node-clients.json"

func readClientsFixture(t *testing.T) ([]byte, core.ListNodeClientsResponse) {
	t.Helper()
	b, err := os.ReadFile(clientsFixture)
	if err != nil {
		t.Fatal(err)
	}
	var l core.ListNodeClientsResponse
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&l); err != nil {
		t.Fatalf("fixture does not decode as core.ListNodeClientsResponse: %v", err)
	}
	return b, l
}

// The writer gives the fixture back byte for byte, and the fixture has
// every field the types encode, with the same JSON types.
func TestClientsFixture(t *testing.T) {
	want, l := readClientsFixture(t)
	var got bytes.Buffer
	if err := writeClientsJSON(&got, l); err != nil {
		t.Fatal(err)
	}
	if got.String() != string(want) {
		t.Errorf("gaia nodes clients -o json differs from the fixture\ngot:\n%s\nwant:\n%s", got.String(), want)
	}
	var raw struct {
		Nodes []json.RawMessage `json:"nodes"`
	}
	if err := json.Unmarshal(want, &raw); err != nil {
		t.Fatal(err)
	}
	zeroRow, _ := json.Marshal(core.NodeClients{Clients: []core.NodeClient{}, Skipped: []core.SkippedDir{}})
	zeroClient, _ := json.Marshal(core.NodeClient{Searched: []string{}})
	zeroSkipped, _ := json.Marshal(core.SkippedDir{})
	skipped := 0
	for _, r := range raw.Nodes {
		if got, want := jsonKinds(t, r), jsonKinds(t, zeroRow); !reflect.DeepEqual(got, want) {
			t.Errorf("fixture row fields %v, core.NodeClients encodes %v", sortedPairs(got), sortedPairs(want))
		}
		var row struct {
			Clients []json.RawMessage `json:"clients"`
			Skipped []json.RawMessage `json:"skipped"`
		}
		_ = json.Unmarshal(r, &row)
		for _, c := range row.Clients {
			if got, want := jsonKinds(t, c), jsonKinds(t, zeroClient); !reflect.DeepEqual(got, want) {
				t.Errorf("fixture client fields %v, core.NodeClient encodes %v", sortedPairs(got), sortedPairs(want))
			}
		}
		for _, s := range row.Skipped {
			skipped++
			if got, want := jsonKinds(t, s), jsonKinds(t, zeroSkipped); !reflect.DeepEqual(got, want) {
				t.Errorf("fixture skipped fields %v, core.SkippedDir encodes %v", sortedPairs(got), sortedPairs(want))
			}
		}
	}
	if skipped == 0 {
		t.Error("the fixture has no skipped directory to check")
	}
}

// columns splits a table line on the tabwriter's padding.
func columns(line string) []string {
	return regexp.MustCompile(`  +`).Split(strings.TrimSpace(line), -1)
}

func TestClientsText(t *testing.T) {
	_, l := readClientsFixture(t)
	var out bytes.Buffer
	if err := writeClientsText(&out, l); err != nil {
		t.Fatal(err)
	}
	want := [][]string{
		{"NODE", "CLIENT", "PATH", "FOUND BY"},
		{"gaia-studio", "claude", "/opt/agents/bin/claude", "named"},
		{"gaia-studio", "opencode", "not found (searched /opt/agents/bin, /usr/local/bin, /usr/bin, /bin, /home/user/.local/bin)", "-"},
		{"gaia-studio", "-", "left out of the PATH: /home/user/.opencode/bin has mode 0775, writable by group or others (chmod go-w)", "default"},
		{"node-b", "-", `unavailable: node "node-b" is offline (last seen 2026-11-27T14:00:00Z)`, "-"},
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != len(want) {
		t.Fatalf("table:\n%s", out.String())
	}
	for i, line := range lines {
		if got := columns(line); !slices.Equal(got, want[i]) {
			t.Errorf("line %d: %q, want %q", i, got, want[i])
		}
	}
	out.Reset()
	if err := writeClientsText(&out, core.ListNodeClientsResponse{}); err != nil || out.String() != "no nodes registered\n" {
		t.Errorf("empty: %q %v", out.String(), err)
	}
}

// Argument errors fail before any connection.
func TestNodesClientsUsage(t *testing.T) {
	for _, args := range [][]string{{"-o", "yaml"}, {"--bogus"}, {"extra"}} {
		code, out, errOut := runCmd(Nodes, &Client{Dir: t.TempDir()}, append([]string{"clients"}, args...)...)
		if code != int(core.ExitUsage) || out != "" || !strings.HasPrefix(errOut, "gaia: gaia nodes clients: ") ||
			!strings.Contains(errOut, clientsUsage) {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", args, code, out, errOut)
		}
	}
	code, _, errOut := runCmd(Nodes, &Client{Dir: t.TempDir()}, "clients", "-h")
	if code != 0 || !strings.Contains(errOut, clientsUsage) {
		t.Errorf("-h: exit %d, stderr %q", code, errOut)
	}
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

// clientsRouter routes each node by name; any other is unreachable.
type clientsRouter map[string]host.NodeSessions

func (r clientsRouter) Route(n core.Node) (host.NodeSessions, error) {
	if ns, ok := r[n.Name]; ok {
		return ns, nil
	}
	return nil, errors.New("no route in this test")
}

// `gaia nodes clients` against a real host with two nodes in process: one
// finds claude in a named directory, one (over the node API) in a
// default; opencode is nowhere and lists what was searched; an offline
// node and a node without the route are unavailable; the exit is 0 and
// the JSON has the fixture's keys. The clients are files never run.
func TestNodesClientsAgainstHost(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("the node runs on linux and darwin")
	}
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	now := time.Date(2026, 11, 27, 14, 0, 0, 0, time.UTC)
	router := clientsRouter{}
	srv := host.New(st, host.Options{Now: func() time.Time { return now }, Nodes: router})
	register := func(name string) {
		t.Helper()
		_, err := srv.Register(ctx, core.RegisterNodeRequest{Name: name, TailnetIdentity: "id-" + name,
			OS: "linux", Arch: "amd64", GaiaVersion: "0.1.0", APIVersion: core.APIVersion})
		if err != nil {
			t.Fatal(err)
		}
	}
	register("node-off")
	now = now.Add(24 * time.Hour)
	register("node-a")
	register("node-b")
	register("node-old")

	uid := os.Getuid()
	system := t.TempDir()
	env := func() []string { return []string{"PATH=" + system} }
	named := binDir(t, filepath.Join(t.TempDir(), "named"), "claude")
	spA, err := node.NewSessionPath([]string{named}, t.TempDir(), uid)
	if err != nil {
		t.Fatal(err)
	}
	homeB := t.TempDir()
	defB := binDir(t, filepath.Join(homeB, ".local", "bin"), "claude")
	skipB := binDir(t, filepath.Join(homeB, ".opencode", "bin"), "opencode")
	if err := os.Chmod(skipB, 0o775); err != nil {
		t.Fatal(err)
	}
	spB, err := node.NewSessionPath(nil, homeB, uid)
	if err != nil {
		t.Fatal(err)
	}
	admit := func(context.Context, string) error { return nil }
	apiB := httptest.NewServer(node.SessionHandler(&node.LocalSessions{WorkDir: t.TempDir(), Env: env, SessionPath: spB}, nil, admit, nil))
	defer apiB.Close()
	apiOld := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusNotFound, core.ErrorResponse{Error: core.NewError(core.CodeNotFound, "no such endpoint")})
	}))
	defer apiOld.Close()
	router["node-a"] = &node.LocalSessions{WorkDir: t.TempDir(), Env: env, SessionPath: spA}
	router["node-b"] = &node.SessionClient{HTTP: apiB.Client(), BaseURL: apiB.URL}
	router["node-old"] = &node.SessionClient{HTTP: apiOld.Client(), BaseURL: apiOld.URL}
	c := &Client{Dir: fakeDaemon(t, srv.Handler())}

	code, out, errOut := runCmd(Nodes, c, "clients", "-o", "json")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	fixture, _ := readClientsFixture(t)
	if got, want := jsonKeys(t, []byte(out)), jsonKeys(t, fixture); !slices.Equal(got, want) {
		t.Errorf("keys %v, fixture %v", got, want)
	}
	var l core.ListNodeClientsResponse
	if err := json.Unmarshal([]byte(out), &l); err != nil {
		t.Fatal(err)
	}
	type key struct{ node, client string }
	got := map[key]core.NodeClient{}
	rows := map[string]core.NodeClients{}
	for _, r := range l.Nodes {
		rows[r.Node] = r
		for _, cl := range r.Clients {
			got[key{r.Node, cl.Client}] = cl
		}
	}
	if cl := got[key{"node-a", "claude"}]; !cl.Found || cl.FoundBy != core.FoundNamed || cl.Path != filepath.Join(named, "claude") {
		t.Errorf("node-a claude: %+v", cl)
	}
	if cl := got[key{"node-b", "claude"}]; !cl.Found || cl.FoundBy != core.FoundDefault || cl.Path != filepath.Join(defB, "claude") {
		t.Errorf("node-b claude: %+v", cl)
	}
	if cl := got[key{"node-a", "opencode"}]; cl.Found || !slices.Equal(cl.Searched, []string{named, system}) {
		t.Errorf("node-a opencode: %+v", cl)
	}
	if cl := got[key{"node-b", "opencode"}]; cl.Found || !slices.Equal(cl.Searched, []string{system, defB}) {
		t.Errorf("node-b opencode: %+v", cl)
	}
	if s := rows["node-b"].Skipped; len(s) != 1 || s[0].Dir != skipB {
		t.Errorf("node-b skipped: %+v, want %s", s, skipB)
	}
	for name, want := range map[string]string{"node-off": "is offline", "node-old": "too old to report its clients"} {
		if r := rows[name]; r.State != core.ClientsUnavailable || !strings.Contains(r.Reason, want) {
			t.Errorf("%s: %+v, want unavailable saying %q", name, r, want)
		}
	}

	code, out, errOut = runCmd(Nodes, c, "clients")
	if code != 0 || !strings.Contains(out, "FOUND BY") || !strings.Contains(out, filepath.Join(named, "claude")) ||
		!strings.Contains(out, "unavailable: ") || !strings.Contains(out, "left out of the PATH: "+skipB+" has mode 0775") {
		t.Errorf("text: exit %d\n%s%s", code, out, errOut)
	}
}

// A registered node that accepts the request but never answers is an
// unavailable row, and `gaia nodes clients` exits 0: the host's lookup,
// at its default timeout, gives up before the CLI's default timeout.
func TestNodesClientsUnresponsiveNode(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	router := clientsRouter{}
	srv := host.New(st, host.Options{Nodes: router})
	if _, err := srv.Register(ctx, core.RegisterNodeRequest{Name: "node-slow", TailnetIdentity: "id-node-slow",
		OS: "linux", Arch: "amd64", GaiaVersion: "0.1.0", APIVersion: core.APIVersion}); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	api := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer api.Close()
	defer close(release)
	router["node-slow"] = &node.SessionClient{HTTP: api.Client(), BaseURL: api.URL}
	c := &Client{Dir: fakeDaemon(t, srv.Handler())}

	code, out, errOut := runCmd(Nodes, c, "clients", "-o", "json")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	var l core.ListNodeClientsResponse
	if err := json.Unmarshal([]byte(out), &l); err != nil {
		t.Fatal(err)
	}
	if len(l.Nodes) != 1 || l.Nodes[0].State != core.ClientsUnavailable || !strings.Contains(l.Nodes[0].Reason, "did not answer") {
		t.Errorf("rows %+v, want node-slow unavailable saying it did not answer", l.Nodes)
	}
}

// jsonKeys is the set of object keys, by depth path, in a JSON document.
func jsonKeys(t *testing.T, b []byte) []string {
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
