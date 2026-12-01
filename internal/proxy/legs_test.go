package proxy

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync"
	"testing"
	"time"
)

// Diagnostics for requests sent through the proxy in tests (fix-0007).
// CI has twice seen a proxied body end early ("unexpected EOF") on
// linux/amd64, and it was not reproduced elsewhere. So every leg of a test
// request writes what it saw to one timeline: the client, the front server,
// the proxy's own request to the upstream, and the upstream server. A
// failing test prints that timeline beside the proxy log. Only addresses,
// states, statuses, byte counts and errors are recorded, never a header
// value or a body, so no planted secret can reach the output.

// legs is the timeline of one test case.
type legs struct {
	start time.Time
	mu    sync.Mutex
	lines []string
}

func newLegs() *legs { return &legs{start: time.Now()} }

func (l *legs) addf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	l.mu.Lock() // the time is taken under the lock, so lines are in time order
	defer l.mu.Unlock()
	at := time.Since(l.start)
	l.lines = append(l.lines, fmt.Sprintf("%10.3fms %s", float64(at.Microseconds())/1000, msg))
}

func (l *legs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

// connStates records each state change of a server's connections.
func connStates(l *legs, server string) func(net.Conn, http.ConnState) {
	return func(c net.Conn, s http.ConnState) {
		l.addf("%s conn %s<-%s %s", server, c.LocalAddr(), c.RemoteAddr(), s)
	}
}

// legWriter counts what an upstream handler writes and keeps the first
// write error. Unwrap lets http.ResponseController flush and hijack.
type legWriter struct {
	http.ResponseWriter
	n   int64
	err error
}

func (w *legWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	w.n += int64(n)
	if err != nil && w.err == nil {
		w.err = err
	}
	return n, err
}

func (w *legWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// legBody counts the bytes read from a body and records how the reading
// ended: at the first error (io.EOF included), or at Close if before that.
type legBody struct {
	io.ReadCloser
	l    *legs
	name string

	mu    sync.Mutex
	n     int64
	ended bool
}

func (b *legBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.n += int64(n)
	if err != nil && !b.ended {
		b.ended = true
		b.l.addf("%s ended after %d bytes: %v", b.name, b.n, err)
	}
	return n, err
}

func (b *legBody) Close() error {
	err := b.ReadCloser.Close()
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.ended {
		b.ended = true
		b.l.addf("%s closed after %d bytes, before its end", b.name, b.n)
	}
	return err
}

// gotConn records the connection a request was sent on.
func gotConn(l *legs, leg string) *httptrace.ClientTrace {
	return &httptrace.ClientTrace{GotConn: func(i httptrace.GotConnInfo) {
		l.addf("%s on conn %s->%s reused=%v wasIdle=%v idleTime=%v",
			leg, i.Conn.LocalAddr(), i.Conn.RemoteAddr(), i.Reused, i.WasIdle, i.IdleTime)
	}}
}

// legTransport is the proxy's transport to the upstream, recording the
// connection each request went out on, the response and the read of its
// body. It changes nothing it passes on.
type legTransport struct {
	base http.RoundTripper
	l    *legs
}

func (t *legTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.WithContext(httptrace.WithClientTrace(r.Context(), gotConn(t.l, "proxy->upstream request")))
	res, err := t.base.RoundTrip(r)
	if err != nil {
		t.l.addf("proxy->upstream round trip failed: %v", err)
		return nil, err
	}
	t.l.addf("proxy->upstream response %d, content-length %d, transfer-encoding %q",
		res.StatusCode, res.ContentLength, res.TransferEncoding)
	if rwc, ok := res.Body.(io.ReadWriteCloser); ok && res.StatusCode == http.StatusSwitchingProtocols {
		// An upgrade's body is the connection, which the proxy writes to.
		res.Body = &legConn{legBody: legBody{ReadCloser: rwc, l: t.l, name: "proxy read of the upgraded upstream"}, w: rwc}
	} else if res.Body != nil && res.Body != http.NoBody {
		res.Body = &legBody{ReadCloser: res.Body, l: t.l, name: "proxy read of the upstream body"}
	}
	return res, nil
}

// legConn is a legBody over an upgraded connection: writes pass through.
type legConn struct {
	legBody
	w io.Writer
}

func (c *legConn) Write(p []byte) (int, error) { return c.w.Write(p) }

// traceLegs puts p's upstream requests on up's timeline. Each route keeps
// the transport New gave it underneath.
func traceLegs(p *Proxy, up *upstream) {
	for _, rt := range p.routes {
		rt.rp.Transport = &legTransport{base: rt.rp.Transport, l: up.legs}
	}
}

// newFront serves h as the proxy the client calls, its connections on
// up's timeline.
func newFront(t *testing.T, up *upstream, h http.Handler) *httptest.Server {
	t.Helper()
	front := httptest.NewUnstartedServer(h)
	front.Config.ConnState = connStates(up.legs, "front")
	front.Start()
	return front
}

// clientDo sends req with the shared default client, recording the
// connection, the response and the read of its body on up's timeline.
func clientDo(up *upstream, req *http.Request) (*http.Response, error) {
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), gotConn(up.legs, "client request")))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		up.legs.addf("client request failed: %v", err)
		return nil, err
	}
	up.legs.addf("client response %d, content-length %d, transfer-encoding %q",
		res.StatusCode, res.ContentLength, res.TransferEncoding)
	res.Body = &legBody{ReadCloser: res.Body, l: up.legs, name: "client read of the proxied body"}
	return res, nil
}

// reportLegs prints, when the test fails, the proxy log and the timeline
// of every leg. Register it after the servers, so it runs before their
// cleanups close them; the test's own deferred front.Close has run by then,
// so the proxy writes no more to log.
func reportLegs(t *testing.T, up *upstream, log *bytes.Buffer) {
	t.Helper()
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("proxy log:\n%s\nlegs:\n%s", log.String(), up.legs.String())
		}
	})
}
