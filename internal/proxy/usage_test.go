package proxy

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/techspeque/gaia/internal/core"
)

// usageLog is a UsageRecorder that keeps every event. With hold set, each
// call waits for it to close, as a store that lags.
type usageLog struct {
	mu  sync.Mutex
	evs []UsageEvent

	hold        chan struct{}
	inflight    int // calls under way
	maxInflight int // the most calls under way at once
}

func (l *usageLog) RecordUsage(_ context.Context, e UsageEvent) {
	l.mu.Lock()
	l.inflight++
	l.maxInflight = max(l.maxInflight, l.inflight)
	l.mu.Unlock()
	if l.hold != nil {
		<-l.hold
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.evs = append(l.evs, e)
	l.inflight--
}

// calls returns the calls under way and the most at once.
func (l *usageLog) calls() (inflight, most int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.inflight, l.maxInflight
}

func (l *usageLog) all() []UsageEvent {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]UsageEvent(nil), l.evs...)
}

// wait returns the events once there are n, failing after a while.
func (l *usageLog) wait(t *testing.T, n int) []UsageEvent {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		evs := l.all()
		if len(evs) >= n || time.Now().After(deadline) {
			if len(evs) != n {
				t.Fatalf("%d usage events, want %d", len(evs), n)
			}
			return evs
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func i64(v int64) *int64 { return &v }

func fmtCount(p *int64) string {
	if p == nil {
		return "unknown"
	}
	return fmt.Sprint(*p)
}

func sameCount(a, b *int64) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}

// fixtureCase is a recorded body and what it counts (testdata/usage/README.md).
type fixtureCase struct {
	file, provider, contentType, model string
	in, out                            int64
}

var fixtureCases = []fixtureCase{
	{"anthropic-message.json", "anthropic", "application/json", "claude-test-model-1", 1545, 87},
	{"anthropic-stream.sse", "anthropic", "text/event-stream", "claude-test-model-2", 1536, 42},
	{"openai-chat.json", "openai", "application/json", "gpt-test-model-1", 733, 58},
	{"openai-chat-stream.sse", "openai", "text/event-stream", "gpt-test-model-2", 219, 17},
	{"openai-responses.json", "openai", "application/json", "gpt-test-model-3", 3021, 311},
	{"openai-responses-stream.sse", "openai", "text/event-stream; charset=utf-8", "gpt-test-model-4", 88, 9},
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("../../testdata/usage/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// sendThrough serves body from an upstream with header hdr, written in
// chunks of chunk bytes (all at once when 0), sends one request through
// a capturing proxy on provider's route, and returns what the client got
// and the event recorded.
func sendThrough(t *testing.T, provider string, status int, hdr map[string]string, body []byte, chunk int) ([]byte, UsageEvent) {
	t.Helper()
	up := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		for k, v := range hdr {
			w.Header().Set(k, v)
		}
		w.WriteHeader(status)
		writeChunks(w, body, chunk)
	})
	rec := &usageLog{}
	h, log := serveWith(t, up, fakeAuth{provider: provider}, rec, providerRow(provider))
	reportLegs(t, up, log)
	front := newFront(t, up, h)
	defer front.Close()
	got := post(t, up, front.URL, providerRow(provider).Route)
	return got, rec.wait(t, 1)[0]
}

func providerRow(name string) core.Provider { return provider(name) }

func writeChunks(w http.ResponseWriter, body []byte, chunk int) {
	rc := http.NewResponseController(w)
	if chunk <= 0 {
		_, _ = w.Write(body)
		return
	}
	for len(body) > 0 {
		n := min(chunk, len(body))
		_, _ = w.Write(body[:n])
		_ = rc.Flush()
		body = body[n:]
	}
}

// post sends a request on route to the proxy at base and returns the
// body the client received. It asks for no compression, so the client
// sees the upstream's bytes as sent. The request's legs go on up's
// timeline.
func post(t *testing.T, up *upstream, base, route string) []byte {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, base+core.ProxyPrefix+route+"/v1/messages", strings.NewReader(`{}`))
	req.Header.Set("x-api-key", plantedToken)
	req.Header.Set("Accept-Encoding", "identity")
	res, err := clientDo(up, req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestUsageFixtures: for each recorded shape, plain and streamed, the
// recorded model and counts are the fixture's, and the client gets the
// upstream's bytes unchanged; delivered whole or a byte at a time.
func TestUsageFixtures(t *testing.T) {
	for _, c := range fixtureCases {
		body := readFixture(t, c.file)
		for _, chunk := range []int{0, 1, 7} {
			t.Run(fmt.Sprintf("%s/chunk%d", c.file, chunk), func(t *testing.T) {
				got, ev := sendThrough(t, c.provider, http.StatusOK, map[string]string{"Content-Type": c.contentType}, body, chunk)
				if !bytes.Equal(got, body) {
					t.Fatalf("client got %d bytes, upstream sent %d; they differ", len(got), len(body))
				}
				if ev.Model != c.model || !sameCount(ev.TokensIn, i64(c.in)) || !sameCount(ev.TokensOut, i64(c.out)) {
					t.Errorf("event model %q in %s out %s, want %q %d %d",
						ev.Model, fmtCount(ev.TokensIn), fmtCount(ev.TokensOut), c.model, c.in, c.out)
				}
				if ev.Session != testSession || ev.Credential != testCredential || ev.Provider != c.provider || ev.At.IsZero() {
					t.Errorf("event %+v does not name the grant", ev)
				}
			})
		}
	}
}

// TestUsageUnknownCounts: a body the capture cannot read whole is still
// forwarded byte for byte, and yields one event with unknown counts.
func TestUsageUnknownCounts(t *testing.T) {
	anth := readFixture(t, "anthropic-message.json")
	anthStream := readFixture(t, "anthropic-stream.sse")
	oaStream := readFixture(t, "openai-chat-stream.sse")
	json := map[string]string{"Content-Type": "application/json"}
	sse := map[string]string{"Content-Type": "text/event-stream"}
	cut := func(b []byte, marker string) []byte { return b[:bytes.Index(b, []byte(marker))] }
	for _, c := range []struct {
		name, provider string
		status         int
		hdr            map[string]string
		body           []byte
		model          string
	}{
		{"malformed json", "anthropic", 200, json, []byte(`{"model":"m","usage":{"input_tokens":1,`), ""},
		{"not json", "openai", 200, json, []byte("\x00\xff binary \r\n"), ""},
		{"truncated json", "anthropic", 200, json, anth[:len(anth)/2], ""},
		{"stream cut before message_stop", "anthropic", 200, sse, cut(anthStream, "event: message_stop"), "claude-test-model-2"},
		{"stream cut before DONE", "openai", 200, sse, cut(oaStream, "data: [DONE]"), "gpt-test-model-2"},
		{"malformed stream", "anthropic", 200, sse, []byte("event: message_start\ndata: {not json\n\n"), ""},
		{"malformed delta then message_stop", "anthropic", 200, sse, []byte(
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"m\",\"usage\":{\"input_tokens\":10,\"output_tokens\":1}}}\n\n" +
				"event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":\n\n" +
				"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"), "m"},
		{"malformed chunk then DONE", "openai", 200, sse, []byte(
			"data: {\"model\":\"m\",\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":1}}\n\n" +
				"data: {\"model\":\"m\",\"usage\":\n\n" +
				"data: [DONE]\n\n"), "m"},
		{"unknown encoding", "anthropic", 200, map[string]string{"Content-Type": "application/json", "Content-Encoding": "br"}, anth, ""},
		{"error with no usage", "openai", 429, json, []byte(`{"error":{"type":"rate_limit","message":"invented"}}`), ""},
		{"empty", "openai", 200, json, nil, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, ev := sendThrough(t, c.provider, c.status, c.hdr, c.body, 3)
			if !bytes.Equal(got, c.body) {
				t.Fatalf("client got %q, upstream sent %q", got, c.body)
			}
			if ev.TokensIn != nil || ev.TokensOut != nil || ev.Model != c.model {
				t.Errorf("event model %q in %s out %s, want %q and unknown counts",
					ev.Model, fmtCount(ev.TokensIn), fmtCount(ev.TokensOut), c.model)
			}
		})
	}
}

// TestUsageGzip: a gzip body is forwarded compressed, unchanged, and its
// usage read from the copy; plain and streamed.
func TestUsageGzip(t *testing.T) {
	for _, c := range fixtureCases {
		var z bytes.Buffer
		zw := gzip.NewWriter(&z)
		_, _ = zw.Write(readFixture(t, c.file))
		_ = zw.Close()
		t.Run(c.file, func(t *testing.T) {
			got, ev := sendThrough(t, c.provider, 200, map[string]string{"Content-Type": c.contentType, "Content-Encoding": "gzip"}, z.Bytes(), 64)
			if !bytes.Equal(got, z.Bytes()) {
				t.Fatal("the compressed body changed on the way")
			}
			if ev.Model != c.model || !sameCount(ev.TokensIn, i64(c.in)) || !sameCount(ev.TokensOut, i64(c.out)) {
				t.Errorf("event %q %s %s", ev.Model, fmtCount(ev.TokensIn), fmtCount(ev.TokensOut))
			}
		})
	}
}

// TestUsageNoEventWhenUpstreamDown: no response, no event.
func TestUsageNoEventWhenUpstreamDown(t *testing.T) {
	up := downUpstream(t)
	rec := &usageLog{}
	h, _ := serveWith(t, up, fakeAuth{provider: "anthropic"}, rec, provider("anthropic"))
	req := httptest.NewRequest(http.MethodPost, core.ProxyPrefix+"/anthropic/v1/messages", strings.NewReader("{}"))
	req.Header.Set("x-api-key", plantedToken)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusBadGateway || len(rec.all()) != 0 {
		t.Errorf("status %d, %d events", rr.Code, len(rec.all()))
	}
}

// TestUsageRefusedNoEvent: a request refused before the upstream records
// nothing.
func TestUsageRefusedNoEvent(t *testing.T) {
	up := newUpstream(t, nil)
	rec := &usageLog{}
	h, _ := serveWith(t, up, fakeAuth{provider: "openai"}, rec, provider("anthropic"))
	req := httptest.NewRequest(http.MethodPost, core.ProxyPrefix+"/anthropic/v1/messages", strings.NewReader("{}"))
	req.Header.Set("x-api-key", plantedToken)
	h.ServeHTTP(httptest.NewRecorder(), req)
	if len(rec.all()) != 0 {
		t.Errorf("%d events for a refused request", len(rec.all()))
	}
}

// bigBody is a reader of n bytes: a stream of SSE events, or one JSON
// document, made as it is read.
type bigBody struct {
	n, sent int
	sse     bool
	pending []byte
}

func (b *bigBody) Read(p []byte) (int, error) {
	if b.sent >= b.n {
		return 0, io.EOF
	}
	if len(b.pending) == 0 {
		switch {
		case b.sse && b.sent == 0:
			b.pending = []byte(`event: message_start` + "\n" +
				`data: {"type":"message_start","message":{"model":"big","usage":{"input_tokens":7,"output_tokens":1}}}` + "\n\n")
		case b.sse:
			b.pending = []byte(`event: content_block_delta` + "\n" +
				`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"` +
				strings.Repeat("x", 4000) + `"}}` + "\n\n")
		case b.sent == 0:
			b.pending = []byte(`{"model":"big","content":"`)
		default:
			b.pending = bytes.Repeat([]byte("y"), 32<<10)
		}
		if rem := b.n - b.sent; !b.sse && len(b.pending) > rem { // a stream ends on a whole event
			b.pending = b.pending[:rem]
		}
	}
	n := copy(p, b.pending)
	b.pending, b.sent = b.pending[n:], b.sent+n
	return n, nil
}

// tail ends a big stream properly, so its counts are complete. The body
// before it ends on a whole event: a malformed one would void the counts.
var bigTail = []byte("\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":99}}\n\n" +
	"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")

// TestUsageBoundedMemory: a 100 MB streamed response and a 100 MB plain
// response are forwarded whole, and the capture never holds more than its
// fixed bound; the stream's counts are still read.
func TestUsageBoundedMemory(t *testing.T) {
	if testing.Short() {
		t.Skip("100 MB through the proxy")
	}
	const size = 100 << 20
	for _, sse := range []bool{true, false} {
		t.Run(fmt.Sprintf("sse=%v", sse), func(t *testing.T) {
			ct := "application/json"
			if sse {
				ct = "text/event-stream"
			}
			up := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", ct)
				_, _ = io.Copy(w, &bigBody{n: size, sse: sse})
				if sse {
					_, _ = w.Write(bigTail)
				}
			})
			rec := &usageLog{}
			h, log := serveWith(t, up, fakeAuth{provider: "anthropic"}, rec, provider("anthropic"))
			reportLegs(t, up, log)
			var mu sync.Mutex
			peak := -1
			h.captured = func(c *capture) {
				mu.Lock()
				peak = c.peak
				mu.Unlock()
			}
			front := newFront(t, up, h)
			defer front.Close()
			req, _ := http.NewRequest(http.MethodPost, front.URL+core.ProxyPrefix+"/anthropic/v1/messages", strings.NewReader("{}"))
			req.Header.Set("x-api-key", plantedToken)
			res, err := clientDo(up, req)
			if err != nil {
				t.Fatal(err)
			}
			hash := sha256.New()
			n, err := io.Copy(hash, res.Body)
			res.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			want := sha256.New()
			wn, _ := io.Copy(want, &bigBody{n: size, sse: sse})
			if sse {
				want.Write(bigTail)
				wn += int64(len(bigTail))
			}
			if n != wn || !bytes.Equal(hash.Sum(nil), want.Sum(nil)) {
				t.Fatalf("client got %d bytes, want %d, or they differ", n, wn)
			}
			ev := rec.wait(t, 1)[0]
			mu.Lock()
			defer mu.Unlock()
			bound := MaxUsageBody
			if sse {
				bound = MaxUsageEvent
			}
			if peak < 0 || peak > bound {
				t.Errorf("capture held %d bytes at most, bound %d", peak, bound)
			}
			if sse && (ev.Model != "big" || !sameCount(ev.TokensIn, i64(7)) || !sameCount(ev.TokensOut, i64(99))) {
				t.Errorf("stream event %q %s %s", ev.Model, fmtCount(ev.TokensIn), fmtCount(ev.TokensOut))
			}
			if !sse && (ev.TokensIn != nil || ev.TokensOut != nil) {
				t.Errorf("an oversized plain body has counts %s %s", fmtCount(ev.TokensIn), fmtCount(ev.TokensOut))
			}
		})
	}
}

// TestCaptureLongEventSkipped: one streamed event longer than the bound is
// skipped, the rest of the stream still read, and the memory held stays
// under the bound.
func TestCaptureLongEventSkipped(t *testing.T) {
	c := newCapture(core.UsageAnthropic, http.Header{"Content-Type": {"text/event-stream"}})
	stream := readFixture(t, "anthropic-stream.sse")
	head, rest, _ := bytes.Cut(stream, []byte("event: content_block_start"))
	c.write(head)
	c.write([]byte("event: huge\ndata: "))
	chunk := bytes.Repeat([]byte("z"), 64<<10)
	for range 3 * MaxUsageEvent / len(chunk) {
		c.write(chunk)
	}
	c.write([]byte("\n\nevent: content_block_start"))
	c.write(rest)
	c.eof = true
	st := c.result()
	if c.peak > MaxUsageEvent || !st.complete || !sameCount(st.in, i64(1536)) || !sameCount(st.out, i64(42)) {
		t.Errorf("peak %d, state %+v", c.peak, st)
	}
}

// TestSSELineEndings: CRLF and CR line endings, a data field split over
// two lines and a last event with no blank line after it are read.
func TestSSELineEndings(t *testing.T) {
	for _, nl := range []string{"\n", "\r\n", "\r"} {
		c := newCapture(core.UsageOpenAI, http.Header{"Content-Type": {"text/event-stream"}})
		s := `data: {"model":"m",` + nl + `data: "usage":{"prompt_tokens":3,"completion_tokens":4}}` + nl + nl + "data: [DONE]"
		for i := range len(s) {
			c.write([]byte{s[i]})
		}
		c.eof = true
		if st := c.result(); !st.complete || st.model != "m" || !sameCount(st.in, i64(3)) || !sameCount(st.out, i64(4)) {
			t.Errorf("%q: %+v", nl, st)
		}
	}
}

// TestCaptureReadFailure: a body whose read fails has unknown counts.
func TestCaptureReadFailure(t *testing.T) {
	c := newCapture(core.UsageOpenAI, http.Header{"Content-Type": {"application/json"}})
	b := &usageBody{ReadCloser: io.NopCloser(io.MultiReader(bytes.NewReader(readFixture(t, "openai-chat.json")),
		errReader{})), c: c, done: func() {}}
	_, _ = io.ReadAll(b)
	_ = b.Close()
	if st := c.result(); st.complete {
		t.Errorf("a failed read gave complete counts: %+v", st)
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
