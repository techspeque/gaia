package node

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/techspeque/gaia/internal/core"
)

func fwdID(b byte) core.SessionID { return core.NewSessionID([16]byte{0xf0, b}) }

// seen is one request as an upstream received it.
type seen struct {
	method, path, rawQuery, body string
	header                       http.Header
}

// recordingUpstream records each request and answers 200 "ok".
type recordingUpstream struct {
	mu   sync.Mutex
	reqs []seen
}

func (u *recordingUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	u.mu.Lock()
	u.reqs = append(u.reqs, seen{r.Method, r.URL.Path, r.URL.RawQuery, string(b), r.Header.Clone()})
	u.mu.Unlock()
	_, _ = io.WriteString(w, "ok")
}

func (u *recordingUpstream) all() []seen {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]seen(nil), u.reqs...)
}

func holdURL(t *testing.T, f *Forwarder, id core.SessionID) string {
	t.Helper()
	base, err := f.Hold(id)
	if err != nil {
		t.Fatal(err)
	}
	return base
}

// The forwarder binds 127.0.0.1 only and passes each request on a
// provider's route, path under core.ProxyPrefix, with its headers, body and
// query unchanged; any other path is 404 and reaches nothing.
func TestForwarderRoutes(t *testing.T) {
	up := &recordingUpstream{}
	f := &Forwarder{Dir: t.TempDir(), Upstream: up}
	defer f.Close()
	base := holdURL(t, f, fwdID(1))
	u, err := url.Parse(base)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Port() == "" {
		t.Fatalf("base URL %q", base)
	}
	if a, ok := f.Addr().(*net.TCPAddr); !ok || !a.IP.Equal(net.IPv4(127, 0, 0, 1)) {
		t.Fatalf("listening on %v", f.Addr())
	}
	for _, p := range core.Providers {
		body := `{"model":"m","route":"` + p.Name + `"}`
		req, _ := http.NewRequest(http.MethodPost, base+p.Route+"/v1/messages?beta=true&x=%2F", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer gst_token-"+p.Name)
		req.Header.Set("Anthropic-Version", "2023-06-01")
		req.Header.Set("X-Custom", "a, b")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Errorf("%s: %d", p.Route, res.StatusCode)
		}
	}
	got := up.all()
	if len(got) != len(core.Providers) {
		t.Fatalf("upstream saw %d requests, want %d", len(got), len(core.Providers))
	}
	for i, p := range core.Providers {
		s := got[i]
		if s.method != http.MethodPost || s.path != core.ProxyPrefix+p.Route+"/v1/messages" ||
			s.rawQuery != "beta=true&x=%2F" || s.body != `{"model":"m","route":"`+p.Name+`"}` {
			t.Errorf("%s: forwarded %+v", p.Route, s)
		}
		if s.header.Get("Authorization") != "Bearer gst_token-"+p.Name || s.header.Get("Anthropic-Version") != "2023-06-01" ||
			s.header.Get("X-Custom") != "a, b" {
			t.Errorf("%s: headers %v", p.Route, s.header)
		}
	}
	for _, path := range []string{"/", "/api/v1/nodes", "/proxy/anthropic/v1/messages", "/anthropicx/v1", "/nope"} {
		res, err := http.Post(base+path, "application/json", strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", path, res.StatusCode)
		}
	}
	if n := len(up.all()); n != len(core.Providers) {
		t.Errorf("a request off the routes reached the upstream (%d)", n)
	}
}

// A streamed answer arrives event by event, through HostUpstream to a host
// that streams.
func TestForwarderStreams(t *testing.T) {
	next := make(chan struct{})
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != core.ProxyPrefix+"/anthropic/v1/messages" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for i := range 3 {
			_, _ = io.WriteString(w, "event: e"+strconv.Itoa(i)+"\ndata: {}\n\n")
			w.(http.Flusher).Flush()
			select {
			case <-next:
			case <-r.Context().Done():
				return
			}
		}
	}))
	defer host.Close()
	hu, _ := url.Parse(host.URL)
	f := &Forwarder{Dir: t.TempDir(), Upstream: HostUpstream(hu, http.DefaultTransport, nil)}
	defer f.Close()
	base := holdURL(t, f, fwdID(1))
	res, err := http.Post(base+"/anthropic/v1/messages", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if ct := res.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("content type %q", ct)
	}
	br := bufio.NewReader(res.Body)
	for i := range 3 {
		line, err := br.ReadString('\n')
		if err != nil || line != "event: e"+strconv.Itoa(i)+"\n" {
			t.Fatalf("event %d: %q %v", i, line, err)
		}
		_, _ = br.ReadString('\n')
		_, _ = br.ReadString('\n')
		// The next event is only sent once this one arrived.
		next <- struct{}{}
	}
}

// With the host down the forwarder answers 503 with the short plain body,
// within the dial timeout; once the host is back on its address the next
// request succeeds.
func TestForwarderHostDown(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	hu, _ := url.Parse("http://" + addr)
	var logs bytes.Buffer
	f := &Forwarder{Dir: t.TempDir(), Upstream: HostUpstream(hu, http.DefaultTransport, logger(&logs))}
	defer f.Close()
	base := holdURL(t, f, fwdID(1))
	start := time.Now()
	res, err := http.Post(base+"/anthropic/v1/messages", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusServiceUnavailable || string(b) != HostDownMessage ||
		!strings.HasPrefix(res.Header.Get("Content-Type"), "text/plain") {
		t.Errorf("host down: %d %q %q", res.StatusCode, res.Header.Get("Content-Type"), b)
	}
	if took := time.Since(start); took > DialTimeout+time.Second {
		t.Errorf("answered after %s", took)
	}
	if !strings.Contains(logs.String(), "forwarding an API-key request to the host failed") {
		t.Errorf("not logged: %s", logs.String())
	}

	// The host returns on the same address.
	ln, err = net.Listen("tcp", addr)
	if err != nil {
		t.Skipf("the host's address was taken meanwhile: %v", err)
	}
	up := &recordingUpstream{}
	srv := &http.Server{Handler: up}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()
	res, err = http.Post(base+"/anthropic/v1/messages", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	b, _ = io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK || string(b) != "ok" || len(up.all()) != 1 {
		t.Errorf("host back: %d %q", res.StatusCode, b)
	}
}

func dialable(addr string) bool {
	c, err := net.DialTimeout("tcp", addr, time.Second)
	if err == nil {
		_ = c.Close()
	}
	return err == nil
}

// The listener exists while a session is held: the first hold opens it,
// the last release closes it; the port is kept at 0600 and reused by a new
// forwarder on the same directory.
func TestForwarderHoldRelease(t *testing.T) {
	dir := t.TempDir()
	f := &Forwarder{Dir: dir, Upstream: &recordingUpstream{}}
	if f.Addr() != nil {
		t.Fatal("listening before any hold")
	}
	a, b := fwdID(1), fwdID(2)
	base := holdURL(t, f, a)
	if base2 := holdURL(t, f, b); base2 != base {
		t.Errorf("second hold %s, want %s", base2, base)
	}
	addr := strings.TrimPrefix(base, "http://")
	f.Release(a)
	if !dialable(addr) {
		t.Error("closed with a session still held")
	}
	f.Release(a) // again: nothing
	f.Release(b)
	if f.Addr() != nil || dialable(addr) {
		t.Error("still listening after the last release")
	}
	fi, err := os.Stat(filepath.Join(dir, forwarderFile))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("port file: %v %v", fi, err)
	}

	// A new forwarder on the same directory (a restarted daemon) takes the
	// kept port, on a hold and on a rehold.
	g := &Forwarder{Dir: dir, Upstream: &recordingUpstream{}}
	defer g.Close()
	if again := holdURL(t, g, fwdID(3)); again != base {
		t.Errorf("after reopening: %s, want %s", again, base)
	}
	g.Release(fwdID(3))
	h := &Forwarder{Dir: dir, Upstream: &recordingUpstream{}}
	defer h.Close()
	h.Rehold(a)
	if h.Addr() == nil || h.Addr().String() != addr {
		t.Errorf("rehold listens on %v, want %s", h.Addr(), addr)
	}
	if again := holdURL(t, h, fwdID(4)); again != base {
		t.Errorf("hold after rehold: %s, want %s", again, base)
	}
}

// A kept port someone else holds: with no live session a hold moves to a
// new port and keeps it; a rehold (a live session's URL names the port)
// logs an error and holds the session, and the next hold binds once it is
// free.
func TestForwarderPortTaken(t *testing.T) {
	dir := t.TempDir()
	f := &Forwarder{Dir: dir, Upstream: &recordingUpstream{}}
	base := holdURL(t, f, fwdID(1))
	f.Close()
	addr := strings.TrimPrefix(base, "http://")
	squat, err := net.Listen("tcp", addr)
	if err != nil {
		t.Skipf("cannot take the port back: %v", err)
	}

	var logs bytes.Buffer
	r := &Forwarder{Dir: dir, Upstream: &recordingUpstream{}, Logger: logger(&logs)}
	r.Rehold(fwdID(1))
	if r.Addr() != nil || !strings.Contains(logs.String(), "cannot listen on its kept port") ||
		!strings.Contains(logs.String(), "level=ERROR") {
		t.Errorf("rehold on a taken port: %v %s", r.Addr(), logs.String())
	}
	if _, err := r.Hold(fwdID(2)); err == nil {
		t.Error("a new session moved the port from under a live one")
	}
	_ = squat.Close()
	if again := holdURL(t, r, fwdID(2)); again != base {
		t.Errorf("once free: %s, want %s", again, base)
	}
	r.Release(fwdID(1))
	r.Release(fwdID(2))

	squat, err = net.Listen("tcp", addr)
	if err != nil {
		t.Skipf("cannot take the port back: %v", err)
	}
	defer squat.Close()
	g := &Forwarder{Dir: dir, Upstream: &recordingUpstream{}}
	defer g.Close()
	moved := holdURL(t, g, fwdID(3))
	if moved == base {
		t.Fatal("bound a taken port")
	}
	k := &Forwarder{Dir: dir}
	if p, err := k.readPort(); err != nil || "http://127.0.0.1:"+strconv.Itoa(p) != moved {
		t.Errorf("kept port %d %v, want the new one of %s", p, err, moved)
	}
}

// A Listen that fails makes Hold fail and holds nothing; every address it
// is asked for is on 127.0.0.1.
func TestForwarderListenFails(t *testing.T) {
	var asked []string
	f := &Forwarder{Dir: t.TempDir(), Upstream: &recordingUpstream{}, Listen: func(network, addr string) (net.Listener, error) {
		asked = append(asked, network+" "+addr)
		return nil, errors.New("no sockets today")
	}}
	if _, err := f.Hold(fwdID(1)); err == nil || !strings.Contains(err.Error(), "no sockets today") {
		t.Fatalf("hold: %v", err)
	}
	if len(f.live) != 0 || f.Addr() != nil {
		t.Error("a failed hold held the session")
	}
	for _, a := range asked {
		if !strings.HasPrefix(a, "tcp 127.0.0.1:") {
			t.Errorf("asked to listen on %s", a)
		}
	}
	// A Listen that hands back another address is refused too.
	g := &Forwarder{Upstream: &recordingUpstream{}, Listen: func(string, string) (net.Listener, error) {
		return net.Listen("tcp", "[::1]:0")
	}}
	if _, err := g.Hold(fwdID(1)); err == nil {
		g.Close()
		t.Error("held on a listener not on 127.0.0.1")
	}
}
