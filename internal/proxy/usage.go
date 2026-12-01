package proxy

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/techspeque/gaia/internal/core"
)

// Usage capture (plan §2.9, ADR-0005 rule 4). Each upstream response body
// is wrapped in a reader that hands every chunk, after it is read and
// before it is returned to the reverse proxy, to a parser that keeps a
// bounded copy. The bytes the client gets are the same slice, unchanged,
// and nothing waits on the parser but its own CPU. When the body is
// closed, one event is recorded: the model and token counts when the body
// was read whole and parsed completely, and unknown counts otherwise.

// UsageEvent is one upstream response: whose it was, the model it named
// ("" when none) and its token counts, nil when the response carried none
// or could not be read.
type UsageEvent struct {
	Session    core.SessionID
	Credential core.CredentialID
	Provider   string
	Model      string
	TokensIn   *int64
	TokensOut  *int64
	At         time.Time
}

// UsageRecorder takes the usage event of each upstream response. It is
// called once per response, after the body is closed, and must not block
// for long; for responses read from a WebSocket, as they end, from the
// connection's recording worker, so calls may be concurrent across
// connections.
type UsageRecorder interface {
	RecordUsage(ctx context.Context, e UsageEvent)
}

// Bounds of what a capture holds, whatever the length of the body.
const (
	// MaxUsageBody is the most of a plain (or a compressed) body kept to
	// read usage from at its end; a longer body has unknown counts.
	MaxUsageBody = 4 << 20
	// MaxUsageEvent is the most of one streamed event's data kept; a
	// longer event is skipped.
	MaxUsageEvent = 1 << 20
)

// captureUsage is the route's ModifyResponse: it wraps the response body
// in a capture. It never fails the response.
func (p *Proxy) captureUsage(rt *route) func(*http.Response) error {
	return func(res *http.Response) error {
		g, _ := res.Request.Context().Value(grantKey{}).(grant)
		ev := UsageEvent{Session: g.Session, Credential: g.Credential, Provider: rt.Provider.Name}
		ctx := context.WithoutCancel(res.Request.Context())
		if rwc, ok := res.Body.(io.ReadWriteCloser); ok && isWebSocket(res) && rt.Provider.Usage == core.UsageOpenAI {
			// A WebSocket: its server-to-client messages are read from a
			// copy as they pass, one event per response (wsusage.go).
			w := &wsRecorder{rec: p.usage, ctx: ctx, log: p.log, session: g.Session}
			emit := func(r wsResult) {
				e := ev
				e.Model, e.TokensIn, e.TokensOut, e.At = r.model, r.in, r.out, p.now().UTC()
				// Queued for the connection's one recording worker: the
				// bytes read wait for no store (wsRecorder).
				w.add(e)
			}
			if p.wsRecording != nil {
				p.wsRecording(w)
			}
			res.Body = &wsBody{rwc: rwc, c: newWSCapture(rt.Provider.Usage, res.Header, emit), end: p.wsCaptured}
			return nil
		}
		c := newCapture(rt.Provider.Usage, res.Header)
		if res.StatusCode == http.StatusSwitchingProtocols || res.Body == nil || res.Body == http.NoBody {
			// Any other upgrade's body is the connection itself, and an
			// empty body has nothing to read: record the response as is.
			c.eof = res.StatusCode != http.StatusSwitchingProtocols
			p.finish(ctx, c, ev)
			return nil
		}
		res.Body = &usageBody{ReadCloser: res.Body, c: c, done: func() { p.finish(ctx, c, ev) }}
		return nil
	}
}

// finish records the event of a finished capture.
func (p *Proxy) finish(ctx context.Context, c *capture, ev UsageEvent) {
	st := c.result()
	ev.Model, ev.At = st.model, p.now().UTC()
	if st.complete {
		ev.TokensIn, ev.TokensOut = st.in, st.out
	}
	if p.captured != nil {
		p.captured(c)
	}
	p.usage.RecordUsage(ctx, ev)
}

// usageBody passes the upstream body through, feeding each chunk read to
// its capture, and finishes the capture once, on Close.
type usageBody struct {
	io.ReadCloser
	c    *capture
	once sync.Once
	done func()
}

func (b *usageBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.c.write(p[:n])
	}
	switch {
	case err == io.EOF:
		b.c.eof = true
	case err != nil:
		b.c.failed = true
	}
	return n, err
}

func (b *usageBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(b.done)
	return err
}

// Capture modes.
const (
	modeNone    = iota // no usage shape, or an encoding we cannot read
	modePlain          // one JSON document
	modeSSE            // a text/event-stream
	modeEncoded        // gzip or deflate, read at the end
)

// capture reads usage from a copy of a body as it passes. It holds at
// most MaxUsageBody bytes of a plain or compressed body, or MaxUsageEvent
// bytes of one streamed event, and never alters what it is given.
type capture struct {
	shape    core.UsageShape
	mode     int
	sse      bool   // the body is an event stream (under any encoding)
	encoding string // gzip or deflate, in modeEncoded

	buf  []byte // modePlain and modeEncoded: the body so far
	over bool   // the body outgrew MaxUsageBody

	ev sseParser

	eof, failed bool // the body was read to its end; a read failed
	malformed   bool // a streamed event's data was not JSON
	peak        int  // the most bytes held at once, for tests
	st          usageState
}

func newCapture(shape core.UsageShape, h http.Header) *capture {
	c := &capture{shape: shape, mode: modePlain}
	mt, _, _ := mime.ParseMediaType(h.Get("Content-Type"))
	c.sse = mt == "text/event-stream"
	if c.sse {
		c.mode = modeSSE
	}
	switch enc := strings.ToLower(strings.TrimSpace(h.Get("Content-Encoding"))); enc {
	case "", "identity":
	case "gzip", "x-gzip", "deflate":
		c.mode, c.encoding = modeEncoded, enc
	default:
		c.mode = modeNone
	}
	if shape != core.UsageAnthropic && shape != core.UsageOpenAI {
		c.mode = modeNone
	}
	c.ev.on = c.event
	return c
}

// write takes the next chunk of the body. It does not keep p.
func (c *capture) write(p []byte) {
	switch c.mode {
	case modePlain, modeEncoded:
		if c.over {
			return
		}
		if len(c.buf)+len(p) > MaxUsageBody {
			c.over, c.buf = true, nil
			return
		}
		c.buf = append(c.buf, p...)
		c.peak = max(c.peak, len(c.buf))
	case modeSSE:
		c.ev.write(p)
		c.peak = max(c.peak, c.ev.held())
	}
}

// result is what the capture read, once the body is done. Counts are
// complete only for a body read to its end and parsed whole.
func (c *capture) result() usageState {
	if !c.eof || c.failed || c.over {
		c.st.complete = false
		return c.st
	}
	switch c.mode {
	case modePlain:
		c.plain(c.buf)
	case modeSSE:
		c.ev.end()
	case modeEncoded:
		body, ok := inflate(c.encoding, c.buf)
		c.buf = nil
		if !ok {
			c.st.complete = false
			return c.st
		}
		if c.sse {
			c.ev.write(body)
			c.ev.end()
		} else {
			c.plain(body)
		}
	default:
		c.st.complete = false
	}
	if c.malformed { // a completing event after a malformed one does not make it whole
		c.st.complete = false
	}
	c.buf = nil
	return c.st
}

// inflate decompresses body, at most MaxUsageBody bytes of it.
func inflate(encoding string, body []byte) ([]byte, bool) {
	var r io.Reader
	switch encoding {
	case "gzip", "x-gzip":
		zr, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			return nil, false
		}
		r = zr
	case "deflate": // zlib-wrapped as HTTP says, or raw as some servers send
		zr, err := zlib.NewReader(bytes.NewReader(body))
		if err != nil {
			r = flate.NewReader(bytes.NewReader(body))
		} else {
			r = zr
		}
	default:
		return nil, false
	}
	out, err := io.ReadAll(io.LimitReader(r, MaxUsageBody+1))
	if err != nil || len(out) > MaxUsageBody {
		return nil, false
	}
	return out, true
}

// usageState is what has been read so far.
type usageState struct {
	model    string
	in, out  *int64
	complete bool
}

// tokens are the counts of one usage object of either shape.
type tokens struct {
	// Anthropic, and OpenAI's Responses API.
	InputTokens  *int64 `json:"input_tokens"`
	OutputTokens *int64 `json:"output_tokens"`
	// Anthropic's prompt caching: input tokens billed apart.
	CacheCreation *int64 `json:"cache_creation_input_tokens"`
	CacheRead     *int64 `json:"cache_read_input_tokens"`
	// OpenAI's Chat Completions API.
	PromptTokens     *int64 `json:"prompt_tokens"`
	CompletionTokens *int64 `json:"completion_tokens"`
}

// counts returns the input and output counts of t for shape: Anthropic's
// input is its input tokens and both cache counts; OpenAI's is its prompt
// (Chat Completions) or input (Responses) tokens.
func (t *tokens) counts(shape core.UsageShape) (in, out *int64) {
	if t == nil {
		return nil, nil
	}
	if shape == core.UsageAnthropic {
		in = sum(t.InputTokens, t.CacheCreation, t.CacheRead)
		return in, t.OutputTokens
	}
	in, out = t.PromptTokens, t.CompletionTokens
	if in == nil {
		in = t.InputTokens
	}
	if out == nil {
		out = t.OutputTokens
	}
	return in, out
}

// sum adds the counts given, nil when none is.
func sum(vs ...*int64) *int64 {
	var total int64
	seen := false
	for _, v := range vs {
		if v != nil {
			total += *v
			seen = true
		}
	}
	if !seen {
		return nil
	}
	return &total
}

// doc is a response document or a streamed event of either shape.
type doc struct {
	Type  string  `json:"type"`
	Model string  `json:"model"`
	Usage *tokens `json:"usage"`
	// Anthropic's message_start.
	Message *struct {
		Model string  `json:"model"`
		Usage *tokens `json:"usage"`
	} `json:"message"`
	// OpenAI's Responses API stream events.
	Response *struct {
		Model string  `json:"model"`
		Usage *tokens `json:"usage"`
	} `json:"response"`
}

// plain reads a whole JSON document.
func (c *capture) plain(body []byte) {
	var d doc
	if json.Unmarshal(body, &d) != nil {
		c.st.complete = false
		return
	}
	c.st.model = d.Model
	if d.Model == "" && d.Response != nil { // a Responses object nested, as some gateways send
		c.st.model = d.Response.Model
	}
	u := d.Usage
	if u == nil && d.Response != nil {
		u = d.Response.Usage
	}
	c.st.in, c.st.out = u.counts(c.shape)
	c.st.complete = true
}

// event reads one streamed event: its name and its data.
func (c *capture) event(name string, data []byte) {
	if c.shape == core.UsageOpenAI && string(bytes.TrimSpace(data)) == "[DONE]" {
		c.st.complete = true
		return
	}
	var d doc
	if json.Unmarshal(data, &d) != nil {
		c.malformed = true // a malformed stream ends incomplete
		return
	}
	typ := d.Type
	if typ == "" {
		typ = name
	}
	switch c.shape {
	case core.UsageAnthropic:
		switch typ {
		case "message_start":
			if d.Message != nil {
				if d.Message.Model != "" {
					c.st.model = d.Message.Model
				}
				c.st.in, c.st.out = d.Message.Usage.counts(c.shape)
			}
		case "message_delta":
			in, out := d.Usage.counts(c.shape)
			if in != nil {
				c.st.in = in
			}
			if out != nil {
				c.st.out = out
			}
		case "message_stop":
			c.st.complete = true
		}
	case core.UsageOpenAI:
		if d.Model != "" {
			c.st.model = d.Model
		}
		if d.Usage != nil {
			c.st.in, c.st.out = d.Usage.counts(c.shape)
		}
		if d.Response != nil {
			if d.Response.Model != "" {
				c.st.model = d.Response.Model
			}
			if d.Response.Usage != nil {
				c.st.in, c.st.out = d.Response.Usage.counts(c.shape)
			}
			if typ == "response.completed" {
				c.st.complete = true
			}
		}
	}
}

// sseParser splits an event stream into events as bytes arrive. It holds
// the current line and the current event's data, each at most
// MaxUsageEvent bytes; an event that outgrows that is skipped.
type sseParser struct {
	on   func(name string, data []byte)
	line []byte
	data []byte
	name string
	over bool // the current line or event outgrew the bound
	cr   bool // the last byte was a CR, so a following LF ends nothing
}

func (s *sseParser) held() int { return len(s.line) + len(s.data) }

// write takes the next chunk of the stream.
func (s *sseParser) write(p []byte) {
	for len(p) > 0 {
		if s.cr && p[0] == '\n' {
			s.cr = false
			p = p[1:]
			continue
		}
		s.cr = false
		i := bytes.IndexAny(p, "\r\n")
		if i < 0 {
			s.appendLine(p)
			return
		}
		s.appendLine(p[:i])
		s.cr = p[i] == '\r'
		p = p[i+1:]
		s.lineDone()
	}
}

func (s *sseParser) appendLine(p []byte) {
	if s.over {
		return
	}
	if len(s.line)+len(s.data)+len(p) > MaxUsageEvent {
		s.over, s.line, s.data = true, nil, nil
		return
	}
	s.line = append(s.line, p...)
}

// lineDone handles one whole line (SSE field syntax).
func (s *sseParser) lineDone() {
	line := s.line
	s.line = s.line[:0]
	if len(line) == 0 {
		if !s.over && (len(s.data) > 0 || s.name != "") {
			s.on(s.name, s.data)
		}
		s.data, s.name, s.over = s.data[:0], "", false
		return
	}
	if s.over || line[0] == ':' {
		return
	}
	field, value, _ := bytes.Cut(line, []byte(":"))
	value = bytes.TrimPrefix(value, []byte(" "))
	switch string(field) {
	case "data":
		if len(s.data)+1+len(value) > MaxUsageEvent {
			s.over, s.data = true, nil
			return
		}
		if len(s.data) > 0 {
			s.data = append(s.data, '\n')
		}
		s.data = append(s.data, value...)
	case "event":
		s.name = string(value)
	}
}

// end finishes the stream: a last event with no blank line after it is
// still dispatched, as a stream may end without one.
func (s *sseParser) end() {
	if len(s.line) > 0 {
		s.lineDone()
	}
	if len(s.data) > 0 || s.name != "" {
		s.lineDone()
	}
}
