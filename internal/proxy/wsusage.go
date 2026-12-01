package proxy

import (
	"bytes"
	"compress/flate"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"

	"github.com/techspeque/gaia/internal/core"
)

// Usage over a WebSocket (fix-0012, the Human's option (a)). OpenAI's
// Responses API also runs over a WebSocket on GET /v1/responses: the
// client sends response.create messages and reads, as text messages, the
// same events the streaming POST sends, one response at a time on one
// connection (docs/providers.md). After the 101 the reverse proxy copies
// bytes both ways between the client and the upstream connection; the
// upstream side is wrapped here so that every chunk read from it is also
// handed to a frame reader, after it is read and before it is returned for
// the client. The client gets the same slice, unchanged, and the client's
// bytes go to the upstream untouched: nothing on the wire changes.
//
// The reader follows RFC 6455 framing for the server-to-client direction
// (server frames are unmasked; a masked one is unmasked all the same),
// reassembles messages across continuation frames, skips control frames
// and inflates messages compressed under permessage-deflate (RFC 7692),
// keeping the last 32 KiB of output as the next message's dictionary when
// the server takes its context over. Each text message is parsed as one
// stream event. One usage event is recorded per response: with its counts
// at response.completed, and with its model and unknown counts when it
// ends with response.failed, response.incomplete or an error, when a new
// response starts before it ended, or when the connection closes first.
// An error with no response open (a turn refused before it started) is
// one event with unknown counts. A connection that carried no readable response records one event with
// unknown counts, so a connection is never dropped from usage.

// wsWindow is the deflate window: the most a message's compressed data may
// refer back to, and so the dictionary kept across messages.
const wsWindow = 32 << 10

// wsMaxInflate is the most one compressed message may inflate to. A larger
// one is not read, and under context takeover the rest of the connection
// cannot be read either.
const wsMaxInflate = 64 << 20

// wsMaxHeld is the most a WebSocket capture holds at once: one message's
// data as it came (at most MaxUsageEvent), its inflated text (at most
// MaxUsageEvent) and the dictionary.
const wsMaxHeld = 2*MaxUsageEvent + wsWindow

// The tail RFC 7692 has the receiver append to a message's compressed data
// (the sync flush's empty stored block the sender removed), followed by a
// final empty stored block so the inflater stops at the message's end.
var wsDeflateTail = []byte{0x00, 0x00, 0xff, 0xff, 0x01, 0x00, 0x00, 0xff, 0xff}

// WebSocket opcodes (RFC 6455 §5.2).
const (
	wsContinuation = 0x0
	wsText         = 0x1
	wsBinary       = 0x2
	wsClose        = 0x8
	wsPing         = 0x9
	wsPong         = 0xa
)

// isWebSocket reports whether res is the 101 of a WebSocket upgrade.
func isWebSocket(res *http.Response) bool {
	if res.StatusCode != http.StatusSwitchingProtocols {
		return false
	}
	for _, v := range strings.Split(res.Header.Get("Upgrade"), ",") {
		if strings.EqualFold(strings.TrimSpace(v), "websocket") {
			return true
		}
	}
	return false
}

// deflateParams reads the permessage-deflate extension the server accepted
// from its Sec-WebSocket-Extensions: whether messages may be compressed,
// and whether the server keeps its compression context across messages
// (it does unless it agreed to server_no_context_takeover).
func deflateParams(h http.Header) (deflate, takeover bool) {
	for _, v := range h.Values("Sec-WebSocket-Extensions") {
		for _, ext := range strings.Split(v, ",") {
			parts := strings.Split(ext, ";")
			if !strings.EqualFold(strings.TrimSpace(parts[0]), "permessage-deflate") {
				continue
			}
			takeover = true
			for _, p := range parts[1:] {
				name, _, _ := strings.Cut(p, "=")
				if strings.EqualFold(strings.TrimSpace(name), "server_no_context_takeover") {
					takeover = false
				}
			}
			return true, takeover // the server accepts at most one
		}
	}
	return false, false
}

// wsResult is one response read from a WebSocket: its model and counts,
// the counts nil unless complete.
type wsResult struct {
	model   string
	in, out *int64
}

// wsCapture reads frames from a copy of a WebSocket's server-to-client
// bytes. It is not safe for concurrent use; wsBody serialises it.
type wsCapture struct {
	shape    core.UsageShape
	deflate  bool // permessage-deflate was negotiated
	takeover bool // the server keeps its compression context
	emit     func(wsResult)

	// The frame being read.
	hdr     [14]byte
	hn      int  // header bytes held
	inPay   bool // reading the payload
	left    uint64
	op      byte
	fin     bool
	masked  bool
	mask    [4]byte
	maskPos int

	// The message being reassembled.
	inMsg   bool
	msgOp   byte
	msgComp bool
	msg     []byte
	msgOver bool // the message outgrew MaxUsageEvent; its data is dropped

	window []byte // the last wsWindow bytes inflated, under takeover
	out    []byte // scratch for inflated text

	// The response being read.
	open      bool
	model     string
	rIn, rOut *int64
	malformed bool // a message since the last response's end was unreadable

	recorded int  // responses recorded
	blind    bool // the frames can no longer be followed
	peak     int  // the most bytes held at once, for tests
}

func newWSCapture(shape core.UsageShape, h http.Header, emit func(wsResult)) *wsCapture {
	c := &wsCapture{shape: shape, emit: emit}
	c.deflate, c.takeover = deflateParams(h)
	return c
}

// write takes the next chunk read from the upstream. It does not keep p.
func (c *wsCapture) write(p []byte) {
	for len(p) > 0 && !c.blind {
		if !c.inPay {
			p = c.header(p)
			continue
		}
		n := len(p)
		if uint64(n) > c.left {
			n = int(c.left)
		}
		c.payload(p[:n])
		p = p[n:]
		c.left -= uint64(n)
		if c.left == 0 {
			c.frameDone()
		}
	}
}

// header reads header bytes from p and returns what follows them.
func (c *wsCapture) header(p []byte) []byte {
	for len(p) > 0 {
		c.hdr[c.hn] = p[0]
		c.hn++
		p = p[1:]
		need := 2
		if c.hn >= 2 {
			switch c.hdr[1] & 0x7f {
			case 126:
				need += 2
			case 127:
				need += 8
			}
			if c.hdr[1]&0x80 != 0 {
				need += 4
			}
		}
		if c.hn < need {
			continue
		}
		c.frameStart()
		return p
	}
	return p
}

// frameStart checks a whole header and begins its payload.
func (c *wsCapture) frameStart() {
	b0, b1 := c.hdr[0], c.hdr[1]
	c.hn = 0
	c.fin, c.op = b0&0x80 != 0, b0&0x0f
	rsv1 := b0&0x40 != 0
	c.masked = b1&0x80 != 0
	length := uint64(b1 & 0x7f)
	off := 2
	switch length {
	case 126:
		length = uint64(c.hdr[2])<<8 | uint64(c.hdr[3])
		off = 4
	case 127:
		length = 0
		for _, b := range c.hdr[2:10] {
			length = length<<8 | uint64(b)
		}
		off = 10
		if length>>63 != 0 {
			c.lost()
			return
		}
	}
	if c.masked {
		copy(c.mask[:], c.hdr[off:off+4])
		c.maskPos = 0
	}
	switch {
	case b0&0x30 != 0: // RSV2 or RSV3: an extension not negotiated here
		c.lost()
		return
	case c.op >= wsClose:
		if c.op > wsPong || !c.fin || length > 125 || rsv1 {
			c.lost()
			return
		}
	case c.op == wsContinuation:
		if !c.inMsg || rsv1 {
			c.lost()
			return
		}
	case c.op == wsText || c.op == wsBinary:
		if c.inMsg {
			c.lost()
			return
		}
		c.inMsg, c.msgOp, c.msgComp, c.msgOver = true, c.op, rsv1, false
		c.msg = c.msg[:0]
	default: // a reserved opcode
		c.lost()
		return
	}
	c.left, c.inPay = length, true
	if length == 0 {
		c.frameDone()
	}
}

// payload takes payload bytes of the current frame.
func (c *wsCapture) payload(p []byte) {
	if c.op >= wsClose || !c.keeps() || c.msgOver {
		return
	}
	if len(c.msg)+len(p) > MaxUsageEvent {
		c.msgOver, c.msg = true, nil
		return
	}
	start := len(c.msg)
	c.msg = append(c.msg, p...)
	if c.masked {
		for i := start; i < len(c.msg); i++ {
			c.msg[i] ^= c.mask[c.maskPos&3]
			c.maskPos++
		}
	}
	c.peak = max(c.peak, c.held())
}

// keeps reports whether the current message's data is needed: a text
// message to parse, or any compressed message, whose output the next
// message's dictionary may need.
func (c *wsCapture) keeps() bool {
	return c.msgOp == wsText || (c.msgComp && c.takeover)
}

func (c *wsCapture) held() int { return len(c.msg) + len(c.out) + len(c.window) }

// frameDone ends the current frame, and with a final data frame its
// message.
func (c *wsCapture) frameDone() {
	c.inPay = false
	if c.op >= wsClose || !c.fin {
		return
	}
	c.inMsg = false
	data := c.msg
	switch {
	case c.msgComp && !c.deflate:
		c.lost() // compressed with nothing negotiated: unreadable from here
		return
	case c.msgComp && c.msgOver:
		if c.takeover {
			c.lost() // its output is the next message's dictionary
		}
		return
	case c.msgOver || !c.keeps():
		return
	case c.msgComp:
		var ok bool
		if data, ok = c.inflate(data); !ok {
			return
		}
	}
	if c.msgOp == wsText {
		c.message(data)
	}
	c.msg, c.out = c.msg[:0], c.out[:0]
}

// inflate decompresses one message, keeping at most MaxUsageEvent bytes of
// it, and the dictionary under takeover. ok is false when the message is
// not to be parsed: unreadable or too long.
func (c *wsCapture) inflate(comp []byte) (text []byte, ok bool) {
	var dict []byte
	if c.takeover {
		dict = c.window
	}
	r := flate.NewReaderDict(io.MultiReader(bytes.NewReader(comp), bytes.NewReader(wsDeflateTail)), dict)
	defer r.Close()
	var buf [wsWindow]byte
	over, total := false, 0
	c.out = c.out[:0]
	for {
		n, err := r.Read(buf[:])
		total += n
		if total > wsMaxInflate {
			c.lost()
			return nil, false
		}
		if n > 0 {
			if !over && len(c.out)+n <= MaxUsageEvent {
				c.out = append(c.out, buf[:n]...)
			} else {
				over, c.out = true, c.out[:0]
			}
			if c.takeover {
				c.slide(buf[:n])
			}
			c.peak = max(c.peak, c.held())
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			if c.takeover {
				c.lost()
			} else {
				c.malformed = true
			}
			return nil, false
		}
	}
	return c.out, !over
}

// slide appends p to the dictionary, keeping its last wsWindow bytes.
func (c *wsCapture) slide(p []byte) {
	if len(p) >= wsWindow {
		c.window = append(c.window[:0], p[len(p)-wsWindow:]...)
		return
	}
	if drop := len(c.window) + len(p) - wsWindow; drop > 0 {
		c.window = append(c.window[:0], c.window[drop:]...)
	}
	c.window = append(c.window, p...)
}

// message reads one text message as one stream event.
func (c *wsCapture) message(data []byte) {
	var d doc
	if json.Unmarshal(data, &d) != nil {
		c.malformed = true
		return
	}
	if d.Response != nil {
		if d.Type == "response.created" && c.open {
			c.end(false) // the previous response never ended
		}
		c.open = true
		if d.Response.Model != "" {
			c.model = d.Response.Model
		}
		if d.Response.Usage != nil {
			c.rIn, c.rOut = d.Response.Usage.counts(c.shape)
		}
	}
	switch d.Type {
	case "response.completed":
		c.end(true)
	case "response.failed", "response.incomplete":
		c.end(false)
	case "error":
		// With a response open, it ends it. With none, it is a turn
		// refused before response.created (for example an unknown
		// previous_response_id): that turn is recorded too, unknown, and
		// counts as recorded, so the close adds no second event for it.
		c.end(false)
	}
}

// end records the open response: its counts when it completed and every
// message since the last response's end was readable, else unknown.
func (c *wsCapture) end(complete bool) {
	r := wsResult{model: c.model}
	if complete && !c.malformed {
		r.in, r.out = c.rIn, c.rOut
	}
	c.emit(r)
	c.recorded++
	c.open, c.model, c.rIn, c.rOut, c.malformed = false, "", nil, nil, false
}

// lost gives up on the frames: what follows cannot be read. The response
// open now ends unknown at the close.
func (c *wsCapture) lost() {
	c.blind, c.malformed = true, true
	c.msg, c.out = nil, nil
}

// finish ends the capture when the connection closes: a response still
// open is recorded with unknown counts, and a connection that recorded
// nothing, or whose later frames could not be read, records one event
// with unknown counts.
func (c *wsCapture) finish() {
	switch {
	case c.open:
		c.end(false)
	case c.recorded == 0 || c.blind:
		c.emit(wsResult{})
		c.recorded++
	}
	c.msg, c.out, c.window = nil, nil, nil
}

// Bounds of the events of one WebSocket waiting for the store (f-052, the
// Human's option (c)).
const (
	// wsQueue is the most events waiting before folding starts: past it, an
	// event is added into the last waiting event of the same model.
	wsQueue = 64
	// wsQueueMax is the most waiting events in all: past wsQueue, an event
	// of a model with none waiting still takes a place of its own up to
	// here. Past this, it is recorded with no model and unknown counts,
	// folded into the one such waiting event (which may take one place
	// more), so at most wsQueueMax+1 events wait, plus one being recorded.
	wsQueueMax = 2 * wsQueue
)

// wsRecorder records the events of one WebSocket from one worker, in
// order, so a store that lags holds one call of the connection's at a
// time and a bounded queue of the rest. add never waits on the store: the
// bytes are never delayed. When the queue is full, an event is folded into
// the last waiting event of its model (and of its known or unknown
// counts): token totals stay exact and the request count is low for that
// stretch. Folding is logged at WARN once when it starts, and at INFO when
// the queue has drained.
type wsRecorder struct {
	rec     UsageRecorder
	ctx     context.Context
	log     *slog.Logger
	session core.SessionID

	mu      sync.Mutex
	queue   []UsageEvent
	running bool // the worker is running
	folding bool // events have been folded since the queue was last empty
	peak    int  // the most events waiting at once, for tests
}

// add queues e for the worker, starting it when it is not running.
func (w *wsRecorder) add(e UsageEvent) {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case len(w.queue) < wsQueue:
		w.queue = append(w.queue, e)
	default:
		if !w.folding {
			w.folding = true
			w.log.Warn("usage store behind: request counts are low for this connection while token totals stay exact",
				"session", w.session.String(), "waiting", len(w.queue))
		}
		if !w.fold(e) {
			if len(w.queue) >= wsQueueMax {
				e.Model, e.TokensIn, e.TokensOut = "", nil, nil
			}
			if len(w.queue) < wsQueueMax || !w.fold(e) {
				w.queue = append(w.queue, e)
			}
		}
	}
	w.peak = max(w.peak, len(w.queue))
	if !w.running {
		w.running = true
		go w.run()
	}
}

// fold adds e into the last waiting event of the same model whose counts
// are known or unknown alike, and reports whether there was one.
func (w *wsRecorder) fold(e UsageEvent) bool {
	for i := len(w.queue) - 1; i >= 0; i-- {
		q := &w.queue[i]
		if q.Model != e.Model || (q.TokensIn == nil) != (e.TokensIn == nil) || (q.TokensOut == nil) != (e.TokensOut == nil) {
			continue
		}
		q.TokensIn, q.TokensOut, q.At = sum(q.TokensIn, e.TokensIn), sum(q.TokensOut, e.TokensOut), e.At
		return true
	}
	return false
}

// run records the waiting events one at a time until none is left.
func (w *wsRecorder) run() {
	for {
		w.mu.Lock()
		if len(w.queue) == 0 {
			w.running = false
			if w.folding {
				w.folding = false
				w.log.Info("usage store caught up with this connection", "session", w.session.String())
			}
			w.mu.Unlock()
			return
		}
		e := w.queue[0]
		w.queue[0] = UsageEvent{}
		w.queue = w.queue[1:]
		w.mu.Unlock()
		w.rec.RecordUsage(w.ctx, e)
	}
}

// wsBody is the upstream connection of an upgraded response as the
// reverse proxy uses it: reads feed the capture, writes pass straight
// through, and Close finishes the capture once.
type wsBody struct {
	rwc io.ReadWriteCloser

	mu   sync.Mutex
	c    *wsCapture
	done bool
	end  func(*wsCapture) // after finish, for tests
}

func (b *wsBody) Read(p []byte) (int, error) {
	n, err := b.rwc.Read(p)
	if n > 0 {
		b.mu.Lock()
		if !b.done {
			b.c.write(p[:n])
		}
		b.mu.Unlock()
	}
	return n, err
}

func (b *wsBody) Write(p []byte) (int, error) { return b.rwc.Write(p) }

func (b *wsBody) Close() error {
	err := b.rwc.Close()
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.done {
		b.done = true
		b.c.finish()
		if b.end != nil {
			b.end(b.c)
		}
	}
	return err
}
