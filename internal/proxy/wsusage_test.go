package proxy

import (
	"bufio"
	"bytes"
	"compress/flate"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/techspeque/gaia/internal/core"
)

// WebSocket usage capture (fix-0012). Frames are made here from the
// messages in testdata/proxy, as a server and a client would send them.

// The extension offers and answers of the cases.
const (
	extOffer      = "permessage-deflate; client_max_window_bits"
	extTakeover   = "permessage-deflate"
	extNoTakeover = "permessage-deflate; server_no_context_takeover; client_no_context_takeover"
)

// wsEnc makes the frames of one direction of a connection.
type wsEnc struct {
	compress bool // permessage-deflate
	takeover bool // one compression context for the whole connection
	frag     int  // the most payload per frame; 0: one frame per message
	pings    bool // a ping before each message and between its fragments
	mask     bool // client frames are masked
	zw       *flate.Writer
	zbuf     bytes.Buffer
}

// frame is one frame of op, with fin and rsv1 as given.
func (e *wsEnc) frame(op byte, fin, rsv1 bool, payload []byte) []byte {
	b0 := op
	if fin {
		b0 |= 0x80
	}
	if rsv1 {
		b0 |= 0x40
	}
	out := []byte{b0}
	var m byte
	if e.mask {
		m = 0x80
	}
	switch n := len(payload); {
	case n < 126:
		out = append(out, m|byte(n))
	case n <= 0xffff:
		out = append(out, m|126, byte(n>>8), byte(n))
	default:
		out = append(out, m|127)
		for i := 7; i >= 0; i-- {
			out = append(out, byte(uint64(n)>>(8*i)))
		}
	}
	if !e.mask {
		return append(out, payload...)
	}
	key := [4]byte{0x37, 0xfa, 0x21, 0x3d}
	out = append(out, key[:]...)
	for i, b := range payload {
		out = append(out, b^key[i&3])
	}
	return out
}

// deflate compresses one message as RFC 7692 says: a sync flush, its
// empty stored block's four bytes removed.
func (e *wsEnc) deflate(t testing.TB, msg []byte) []byte {
	t.Helper()
	e.zbuf.Reset()
	if e.zw == nil || !e.takeover {
		zw, err := flate.NewWriter(&e.zbuf, flate.BestSpeed)
		if err != nil {
			t.Fatal(err)
		}
		e.zw = zw
	}
	if _, err := e.zw.Write(msg); err != nil {
		t.Fatal(err)
	}
	if err := e.zw.Flush(); err != nil {
		t.Fatal(err)
	}
	b := e.zbuf.Bytes()
	if !bytes.HasSuffix(b, []byte{0, 0, 0xff, 0xff}) {
		t.Fatal("a sync flush without its tail")
	}
	return bytes.Clone(b[:len(b)-4])
}

// message is the frames of one data message.
func (e *wsEnc) message(t testing.TB, op byte, msg []byte) []byte {
	t.Helper()
	payload := msg
	if e.compress {
		payload = e.deflate(t, msg)
	}
	var out []byte
	if e.pings {
		out = append(out, e.frame(wsPing, true, false, []byte("ping"))...)
	}
	first := true
	for {
		n := len(payload)
		if e.frag > 0 && n > e.frag {
			n = e.frag
		}
		fop := op
		if !first {
			fop = wsContinuation
		}
		last := n == len(payload)
		out = append(out, e.frame(fop, last, first && e.compress, payload[:n])...)
		payload, first = payload[n:], false
		if last {
			return out
		}
		if e.pings {
			out = append(out, e.frame(wsPong, true, false, nil)...)
		}
	}
}

// messages is the frames of each text message in turn.
func (e *wsEnc) messages(t testing.TB, msgs [][]byte) []byte {
	t.Helper()
	var out []byte
	for _, m := range msgs {
		out = append(out, e.message(t, wsText, m)...)
	}
	return out
}

// readLines reads a .jsonl fixture under testdata/proxy.
func readLines(t testing.TB, name string) [][]byte {
	t.Helper()
	b, err := os.ReadFile("../../testdata/proxy/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.Split(bytes.TrimSpace(b), []byte("\n"))
}

// wsExchange is what one WebSocket connection through the proxy saw.
type wsExchange struct {
	clientGot   []byte      // what the client received after the 101
	upstreamGot []byte      // what the upstream received after the 101
	upHeader    http.Header // the upgrade request as the upstream got it
	resHeader   http.Header // the 101 as the client got it
	events      []UsageEvent
	peak        int
}

// wsCase is one connection: the 101's extension answer, the bytes each
// side sends after it, how the upstream writes them, and how many events
// to wait for.
type wsCase struct {
	ext    string
	server []byte
	client []byte
	chunk  int // the upstream writes its bytes in chunks of this size; 0: at once
	events int
}

// wsThrough sends one WebSocket connection through a capturing proxy on
// the openai route: the client upgrades, sends c.client and reads to the
// end; the upstream answers 101, reads c.client whole, sends c.server and
// closes.
func wsThrough(t *testing.T, c wsCase) wsExchange {
	t.Helper()
	var x wsExchange
	var mu sync.Mutex
	upDone := make(chan struct{})
	up := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		defer close(upDone)
		conn, brw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
		head := "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: invented\r\n"
		if c.ext != "" {
			head += "Sec-WebSocket-Extensions: " + c.ext + "\r\n"
		}
		_, _ = brw.WriteString(head + "\r\n")
		_ = brw.Flush()
		got := make([]byte, len(c.client))
		_, err = io.ReadFull(brw, got)
		mu.Lock()
		x.upHeader, x.upstreamGot = r.Header.Clone(), got
		mu.Unlock()
		if err != nil {
			t.Errorf("upstream read of the client's bytes: %v", err)
			return
		}
		for b := c.server; len(b) > 0; {
			n := len(b)
			if c.chunk > 0 {
				n = min(n, c.chunk)
			}
			if _, err := conn.Write(b[:n]); err != nil {
				t.Errorf("upstream write: %v", err)
				return
			}
			b = b[n:]
		}
	})
	rec := &usageLog{}
	h, log := serveWith(t, up, fakeAuth{provider: "openai"}, rec, provider("openai"))
	reportLegs(t, up, log)
	finished := make(chan int, 1)
	h.wsCaptured = func(c *wsCapture) { finished <- c.peak }
	front := newFront(t, up, h)
	defer front.Close()

	conn, err := net.Dial("tcp", strings.TrimPrefix(front.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	_, err = io.WriteString(conn, "GET "+core.ProxyPrefix+"/openai/v1/responses HTTP/1.1\r\nHost: gaia.invalid\r\n"+
		"Upgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\n"+
		"Sec-WebSocket-Key: aW52ZW50ZWQgbm9uY2UgMDE=\r\nSec-WebSocket-Extensions: "+extOffer+"\r\n"+
		"Authorization: Bearer "+plantedToken+"\r\nOpenAI-Beta: responses_websockets=invented\r\n\r\n")
	if err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	res, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("status %d, want 101", res.StatusCode)
	}
	x.resHeader = res.Header
	if _, err := conn.Write(c.client); err != nil {
		t.Fatal(err)
	}
	if x.clientGot, err = io.ReadAll(br); err != nil {
		t.Fatalf("client read: %v", err)
	}
	_ = conn.Close() // as a client does once the server is gone; the proxy waits for both sides
	<-upDone
	select {
	case x.peak = <-finished:
	case <-time.After(3 * time.Second):
		t.Error("the WebSocket capture never finished")
		x.peak = -1
	}
	x.events = rec.wait(t, c.events)
	time.Sleep(20 * time.Millisecond) // a late event would show here
	if n := len(rec.all()); n != c.events {
		t.Fatalf("%d usage events, want %d", n, c.events)
	}
	noSecret(t, "proxy log", log.Bytes())
	mu.Lock()
	defer mu.Unlock()
	return x
}

// want is one expected usage event; in < 0 for unknown counts.
type wsWant struct {
	model   string
	in, out int64
}

func checkEvents(t *testing.T, got []UsageEvent, wants ...wsWant) {
	t.Helper()
	if len(got) != len(wants) {
		t.Fatalf("%d events, want %d", len(got), len(wants))
	}
	// Events are recorded from goroutines: compare them as a multiset.
	left := append([]wsWant(nil), wants...)
	for _, e := range got {
		if e.Session != testSession || e.Credential != testCredential || e.Provider != "openai" || e.At.IsZero() {
			t.Errorf("event %+v does not name the grant", e)
		}
		found := false
		for i, w := range left {
			unknown := w.in < 0
			if e.Model == w.model && (unknown && e.TokensIn == nil && e.TokensOut == nil ||
				!unknown && sameCount(e.TokensIn, i64(w.in)) && sameCount(e.TokensOut, i64(w.out))) {
				left = append(left[:i], left[i+1:]...)
				found = true
				break
			}
		}
		if !found {
			t.Errorf("unexpected event: model %q in %s out %s", e.Model, fmtCount(e.TokensIn), fmtCount(e.TokensOut))
		}
	}
	for _, w := range left {
		t.Errorf("missing event: model %q in %d out %d", w.model, w.in, w.out)
	}
}

// The two responses of the server fixture.
var (
	wsFirst  = wsWant{"gpt-test-model-ws-1", 1204, 31}
	wsSecond = wsWant{"gpt-test-model-ws-1", 1490, 17}
)

// TestWSUsage: an opencode-shaped exchange of two responses on one
// connection, plain and under permessage-deflate with and without context
// takeover, in one frame per message or fragmented with control frames
// between, delivered whole or in small pieces: each side receives the
// other's bytes unchanged, and each completed response's tokens are
// recorded, one event each.
func TestWSUsage(t *testing.T) {
	server := readLines(t, "openai-responses-ws-server.jsonl")
	client := readLines(t, "openai-responses-ws-client.jsonl")
	for _, m := range []struct {
		name, ext          string
		compress, takeover bool
	}{
		{"plain", "", false, false},
		{"deflate-takeover", extTakeover, true, true},
		{"deflate-no-takeover", extNoTakeover, true, false},
	} {
		for _, frag := range []int{0, 5} {
			for _, chunk := range []int{0, 1, 13} {
				t.Run(fmt.Sprintf("%s/frag%d/chunk%d", m.name, frag, chunk), func(t *testing.T) {
					se := &wsEnc{compress: m.compress, takeover: m.takeover, frag: frag, pings: frag > 0}
					ce := &wsEnc{compress: m.compress, takeover: m.takeover, frag: frag, mask: true}
					c := wsCase{ext: m.ext, server: se.messages(t, server), client: ce.messages(t, client), chunk: chunk, events: 2}
					c.server = append(c.server, se.frame(wsClose, true, false, []byte{0x03, 0xe8})...)
					x := wsThrough(t, c)
					if !bytes.Equal(x.clientGot, c.server) {
						t.Errorf("the client got %d bytes, the upstream sent %d; they differ", len(x.clientGot), len(c.server))
					}
					if !bytes.Equal(x.upstreamGot, c.client) {
						t.Errorf("the upstream got %d bytes, the client sent %d; they differ", len(x.upstreamGot), len(c.client))
					}
					if got := x.resHeader.Get("Sec-WebSocket-Extensions"); got != m.ext {
						t.Errorf("the client got extensions %q, the upstream answered %q", got, m.ext)
					}
					if got := x.upHeader.Get("Sec-WebSocket-Extensions"); got != extOffer {
						t.Errorf("the upstream got the offer %q, the client sent %q", got, extOffer)
					}
					if got := x.upHeader.Get("Authorization"); got != "Bearer "+plantedKey {
						t.Error("the upstream did not get the key in place of the token")
					}
					checkEvents(t, x.events, wsFirst, wsSecond)
				})
			}
		}
	}
}

// TestWSUsageUnknown: responses that end without completing, a connection
// cut mid-response or mid-frame, frames that cannot be followed and
// messages that cannot be read: the bytes still pass unchanged, and each
// response yields one event with its model and unknown counts, never none.
func TestWSUsageUnknown(t *testing.T) {
	server := readLines(t, "openai-responses-ws-server.jsonl")
	first, second := server[:7], server[7:]
	unknown := func(model string) wsWant { return wsWant{model, -1, -1} }
	m1 := wsFirst.model
	replace := func(msgs [][]byte, i int, typ string) [][]byte {
		out := append([][]byte(nil), msgs...)
		out[i] = bytes.Replace(out[i], []byte(`"type":"response.completed"`), []byte(`"type":"`+typ+`"`), 1)
		return out
	}
	plain := func(msgs ...[][]byte) []byte {
		e := &wsEnc{}
		var out []byte
		for _, m := range msgs {
			out = append(out, e.messages(t, m)...)
		}
		return out
	}
	huge := []byte(`{"type":"response.output_text.delta","delta":"` + strings.Repeat("x", MaxUsageEvent) + `"}`)
	takeover := &wsEnc{compress: true, takeover: true}
	cutCompressed := takeover.messages(t, first)
	cutCompressed = append(cutCompressed, takeover.messages(t, second[:2])...)
	for _, c := range []struct {
		name   string
		ext    string
		server []byte
		wants  []wsWant
	}{
		{"failed", "", plain(replace(first, 6, "response.failed"), second), []wsWant{unknown(m1), wsSecond}},
		{"incomplete", "", plain(replace(first, 6, "response.incomplete"), second), []wsWant{unknown(m1), wsSecond}},
		{"error mid-response", "", plain(first[:4], [][]byte{[]byte(`{"type":"error","error":{"type":"invented","message":"invented"}}`)}, second),
			[]wsWant{unknown(m1), wsSecond}},
		{"cut mid-response", "", plain(first, second[:3]), []wsWant{wsFirst, unknown(m1)}},
		{"cut mid-frame", "", func() []byte { b := plain(first, second); return b[:len(b)-40] }(), []wsWant{wsFirst, unknown(m1)}},
		{"cut in a header", "", append(plain(first), 0x81, 0x7e, 0x01), []wsWant{wsFirst}},
		{"no response", "", nil, []wsWant{unknown("")}},
		{"only an error", "", plain([][]byte{[]byte(`{"type":"error","error":{"type":"invented"}}`)}), []wsWant{unknown("")}},
		{"an error before created after a completed turn", "", plain(first, [][]byte{[]byte(`{"type":"error","error":{"type":"invented"}}`)}),
			[]wsWant{wsFirst, unknown("")}},
		{"errors before created between turns", "", plain(first, [][]byte{[]byte(`{"type":"error","error":{"type":"invented"}}`),
			[]byte(`{"type":"error","error":{"type":"invented"}}`)}, second), []wsWant{wsFirst, unknown(""), unknown(""), wsSecond}},
		{"an error before created then a cut", "", plain(first, [][]byte{[]byte(`{"type":"error","error":{"type":"invented"}}`)}, second[:3]),
			[]wsWant{wsFirst, unknown(""), unknown(m1)}},
		{"a message not JSON", "", plain(first[:3], [][]byte{[]byte(`{"type":"response.output_text.delta",`)}, first[3:], second),
			[]wsWant{unknown(m1), wsSecond}},
		{"a new response before the end", "", plain(first[:5], second), []wsWant{unknown(m1), wsSecond}},
		{"completed too long to read", "", plain(first[:6], [][]byte{append(bytes.TrimSuffix(first[6], []byte("}")),
			[]byte(`,"pad":"`+strings.Repeat("p", MaxUsageEvent)+`"}`)...)}, second), []wsWant{unknown(m1), wsSecond}},
		{"a long delta skipped", "", plain(first[:4], [][]byte{huge}, first[4:], second), []wsWant{wsFirst, wsSecond}},
		{"a reserved opcode", "", append(append(plain(first[:2]), (&wsEnc{}).frame(0x3, true, false, []byte("x"))...),
			plain(first[2:], second)...), []wsWant{unknown(m1)}},
		{"a continuation with no message", "", append(append(plain(first), (&wsEnc{}).frame(wsContinuation, true, false, []byte("x"))...),
			plain(second)...), []wsWant{wsFirst, unknown("")}},
		{"compressed with nothing negotiated", "", (&wsEnc{compress: true, takeover: true}).messages(t, first),
			[]wsWant{unknown("")}},
		{"deflate cut mid-response", extTakeover, cutCompressed, []wsWant{wsFirst, unknown(m1)}},
		{"deflate garbage", extTakeover, append(plain(first), (&wsEnc{}).frame(wsText, true, true, []byte{0xff, 0xff, 0xff, 0xff})...),
			[]wsWant{wsFirst, unknown("")}},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := wsThrough(t, wsCase{ext: c.ext, server: c.server, client: []byte("invented client bytes"), chunk: 7, events: len(c.wants)})
			if !bytes.Equal(x.clientGot, c.server) {
				t.Errorf("the client got %d bytes, the upstream sent %d; they differ", len(x.clientGot), len(c.server))
			}
			checkEvents(t, x.events, c.wants...)
		})
	}
}

// TestWSUsageBoundedMemory: a connection carrying messages far larger
// than the capture's bounds, plain and compressed with context takeover,
// is forwarded whole; the capture holds no more than its fixed bound, and
// the responses whose events it could read still count.
func TestWSUsageBoundedMemory(t *testing.T) {
	if testing.Short() {
		t.Skip("tens of MB through the proxy")
	}
	server := readLines(t, "openai-responses-ws-server.jsonl")
	first, second := server[:7], server[7:]
	var big [][]byte
	for i := range 40 { // 40 deltas of about 900 KB: each under the bound
		big = append(big, []byte(fmt.Sprintf(`{"type":"response.output_text.delta","delta":"%d%s"}`, i, strings.Repeat("abcdefgh", 900<<10/8))))
	}
	big = append(big, []byte(`{"type":"response.output_text.delta","delta":"`+strings.Repeat("q", 6<<20)+`"}`)) // over the bound
	for _, m := range []struct {
		name, ext          string
		compress, takeover bool
	}{
		{"plain", "", false, false},
		{"deflate-takeover", extTakeover, true, true},
	} {
		t.Run(m.name, func(t *testing.T) {
			e := &wsEnc{compress: m.compress, takeover: m.takeover, frag: 64 << 10}
			msgs := append(append(append([][]byte{}, first[:4]...), big...), first[4:]...)
			msgs = append(msgs, second...)
			srv := e.messages(t, msgs)
			x := wsThrough(t, wsCase{ext: m.ext, server: srv, client: nil, chunk: 32 << 10, events: 2})
			if sha256.Sum256(x.clientGot) != sha256.Sum256(srv) {
				t.Fatalf("the client got %d bytes, the upstream sent %d; they differ", len(x.clientGot), len(srv))
			}
			if x.peak <= 0 || x.peak > wsMaxHeld {
				t.Errorf("the capture held %d bytes at most, bound %d", x.peak, wsMaxHeld)
			}
			checkEvents(t, x.events, wsFirst, wsSecond)
		})
	}
}

// TestDeflateParams: the server's answer decides compression and takeover.
func TestDeflateParams(t *testing.T) {
	for _, c := range []struct {
		h                 []string
		deflate, takeover bool
	}{
		{nil, false, false},
		{[]string{"x-other"}, false, false},
		{[]string{"permessage-deflate"}, true, true},
		{[]string{"permessage-deflate; client_max_window_bits=15"}, true, true},
		{[]string{"Permessage-Deflate ; Server_No_Context_Takeover"}, true, false},
		{[]string{"x-other, permessage-deflate; server_no_context_takeover; server_max_window_bits=10"}, true, false},
		{[]string{"x-other", "permessage-deflate"}, true, true},
	} {
		d, tk := deflateParams(http.Header{"Sec-Websocket-Extensions": c.h})
		if d != c.deflate || tk != c.takeover {
			t.Errorf("%q: deflate %v takeover %v, want %v %v", c.h, d, tk, c.deflate, c.takeover)
		}
	}
}

// TestIsWebSocket: only a 101 to websocket is read as one; any other
// upgrade is recorded as before, at once, with unknown counts.
func TestIsWebSocket(t *testing.T) {
	if isWebSocket(&http.Response{StatusCode: 101, Header: http.Header{"Upgrade": {"h2c"}}}) ||
		!isWebSocket(&http.Response{StatusCode: 101, Header: http.Header{"Upgrade": {"WebSocket"}}}) ||
		isWebSocket(&http.Response{StatusCode: 200, Header: http.Header{"Upgrade": {"websocket"}}}) {
		t.Error("isWebSocket")
	}
}
