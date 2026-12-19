package converse

import (
	"encoding/base64"
	"encoding/json/jsontext"
	"errors"

	"charm.land/fantasy/v2"
)

// StreamOptions configures a server-side stream encoder.
type StreamOptions struct {
	// Trace writes the trace member of the metadata event from the finish
	// event's ResponseInfo.Extra, when it carries one. Off, metadata carries
	// the usage only, as recorded replies do.
	Trace bool
}

// StreamEncoder turns fantasy events into ConverseStreamEvent payloads:
//
//	messageStart → contentBlockStart (tool calls only) →
//	contentBlockDelta… → contentBlockStop (one block per part) →
//	messageStop → metadata
//
// Each returned payload is one event's JSON; the eventstream framing and
// its :event-type header are the caller's, as they are in the recorded
// replies. Text and reasoning blocks have no start event and open on their
// first delta; a tool call's contentBlockStart carries its toolUseId and
// name, generated when the call has none. A reasoning part's deltas are
// held until its end, since a client starts the part before its Reasoning,
// and therefore its producer and signature, is known. At the end the part
// is written only when it was made by this API (Reasoning.From) and carries
// a signature or encrypted data: another API's reasoning has no Converse
// shape, and unsigned reasoning is not accepted back. Redacted reasoning
// goes whole as a redactedContent delta; signed reasoning writes the held
// text deltas, then a signature delta. A part that ends with neither writes
// no block.
//
// A provider part has no Converse output shape: one made by this API is
// left out, and one ending without its Provider is an invalid event.
//
// A rune split across two deltas of one part is held until the rest
// arrives, so it is not replaced on the wire; when the part's end brings its
// whole content, that content completes the rune and the held bytes are
// dropped.
//
// A tool call marked Invalid was cut off. Its partial arguments are sent
// once, the block gets no contentBlockStop and the message stops on
// max_tokens, which is how a client reads the call back as Invalid.
//
// Finish closes any block still open, writes messageStop and then metadata
// with the usage; after it, as after Fail, Start, Event, Finish and Fail
// return an error without writing. EventKeepalive has no ConverseStream
// event and produces no payload.
type StreamEncoder struct {
	opts StreamOptions

	usage   fantasy.Usage
	started bool
	// done marks a finished stream, after metadata; failed one that ended
	// with an exception.
	done    bool
	failed  bool
	blocks  map[int]*streamBlock
	wire    []*streamBlock // in contentBlockIndex order, as they open
	truncat bool           // a tool call marked Invalid was seen

	// pending holds the bytes of an incomplete UTF-8 sequence between
	// deltas of one part.
	pendingKind byte
	pendingPart int
	pending     []byte

	buf []byte // reused for each event's JSON
	en  enc    // reused encoder; its cache stays nil, its scratch persists
}

// streamBlock is the encoder's state for one fantasy part.
type streamBlock struct {
	kind fantasy.PartKind
	// skip marks a provider part, which has no Converse output shape.
	skip  bool
	index int
	open  bool
	cut   bool // a tool call marked Invalid: left open by design
	sent  int  // text, reasoning or input bytes written
	id    string
	name  string
	// held is a reasoning part's text deltas, written only at its end.
	held []string
}

const (
	pendingText byte = iota + 1
	pendingReasoning
	pendingInput
)

var errStreamFailed = errors.New("converse: stream already failed")

var errStreamFinished = errors.New("converse: stream already finished")

// NewStreamEncoder returns a server-side ConverseStreamEvent encoder.
func NewStreamEncoder(opts StreamOptions) *StreamEncoder {
	return &StreamEncoder{opts: opts, blocks: make(map[int]*streamBlock), buf: make([]byte, 0, 256)}
}

// Start returns the messageStart payload. Only the first Start writes one;
// later calls return no payload while the stream is open.
func (e *StreamEncoder) Start(info fantasy.ResponseInfo) ([]byte, error) {
	if err := e.ended(); err != nil {
		return nil, err
	}
	if e.started {
		return nil, nil
	}
	e.started = true
	en := e.encoder()
	o := en.Object(nil)
	o.StrAlways("role", RoleAssistant)
	o.End()
	out, err := e.append(nil, en)
	if err != nil {
		return nil, err
	}
	return out[0], nil
}

// Event turns one fantasy event into zero or more event payloads, in order.
// EventFinish is Finish; EventUsage is held for metadata.
func (e *StreamEncoder) Event(ev fantasy.Event) ([][]byte, error) {
	if err := e.ended(); err != nil {
		return nil, err
	}
	switch ev.Kind {
	case fantasy.EventStart:
		if ev.Info == nil {
			return nil, invalid("events", "start event has no response info")
		}
		b, err := e.Start(*ev.Info)
		if err != nil || b == nil {
			return nil, err
		}
		return [][]byte{b}, nil
	case fantasy.EventPartStart:
		return e.partStart(ev)
	case fantasy.EventPartEnd:
		return e.partEnd(ev)
	case fantasy.EventTextDelta:
		return e.delta(nil, ev.Index, pendingText, ev.Delta)
	case fantasy.EventReasoningDelta:
		return e.holdReasoning(ev.Index, ev.Delta)
	case fantasy.EventToolInputDelta:
		return e.delta(nil, ev.Index, pendingInput, ev.Delta)
	case fantasy.EventUsage:
		if ev.Usage != nil {
			e.usage = e.usage.Merge(*ev.Usage)
		}
	case fantasy.EventKeepalive:
		// No ConverseStream event: a gateway that wants one can send its own
		// padding frame.
	case fantasy.EventFinish:
		return e.Finish(ev)
	}
	return nil, nil
}

// encoder starts one event in the reused buffer.
func (e *StreamEncoder) encoder() *enc {
	e.en.B, e.en.Err = e.buf[:0], nil
	return &e.en
}

// append copies a built payload and keeps the buffer for the next event.
func (e *StreamEncoder) append(out [][]byte, en *enc) ([][]byte, error) {
	if en.Err != nil {
		return nil, en.Err
	}
	out = append(out, append([]byte(nil), en.B...))
	e.buf = en.B[:0]
	return out, nil
}

// partStart records a part; a tool call opens its block and writes
// contentBlockStart at once, so its input deltas have a block to belong to.
func (e *StreamEncoder) partStart(ev fantasy.Event) ([][]byte, error) {
	p := ev.Part
	if p == nil {
		return nil, invalid("events", "part start event has no part")
	}
	if _, ok := e.blocks[ev.Index]; ok {
		return nil, invalid("events", "part started twice")
	}
	b := &streamBlock{kind: p.Kind}
	e.blocks[ev.Index] = b
	switch p.Kind {
	case fantasy.PartToolCall:
		if p.ToolCall == nil {
			return nil, invalid("events", "tool call part has no tool call")
		}
		b.id = p.ToolCall.ID
		if b.id == "" {
			b.id = newToolUseID()
		}
		b.name = p.ToolCall.Name
		b.open = true
		b.index = len(e.wire)
		e.wire = append(e.wire, b)
		en := e.encoder()
		o := en.Object(nil)
		o.Int("contentBlockIndex", int64(b.index))
		if o.Name("start") {
			so := en.Object(nil)
			if so.Name("toolUse") {
				to := en.Object(nil)
				to.StrAlways("toolUseId", b.id)
				to.StrAlways("name", b.name)
				to.End()
			}
			so.End()
		}
		o.End()
		return e.append(nil, en)
	case fantasy.PartProvider:
		// Converse has no provider-executed output block. A provider made by
		// another API is skipped; this API's has no shape either.
		b.skip = true
	}
	return nil, nil
}

// partEnd writes what the part's end adds, then contentBlockStop.
func (e *StreamEncoder) partEnd(ev fantasy.Event) ([][]byte, error) {
	p := ev.Part
	if p == nil {
		return nil, invalid("events", "part end event has no part")
	}
	b := e.blocks[ev.Index]
	if b == nil {
		return nil, invalid("events", "part end before its part start")
	}
	var out [][]byte
	var err error
	switch p.Kind {
	case fantasy.PartText:
		if out, err = e.complete(out, ev.Index, pendingText, p.Text, b.sent); err != nil {
			return nil, err
		}
		if b.open {
			if out, err = e.close(out, b); err != nil {
				return nil, err
			}
		}
	case fantasy.PartReasoning:
		r := p.Reasoning
		if r == nil {
			return nil, invalid("events", "reasoning part has no reasoning")
		}
		// The producer and the signature or encrypted data are known only
		// now: another API's reasoning, or unsigned reasoning, writes no
		// block, the held deltas included.
		if !r.From(API, "") || len(r.Signature) == 0 && len(r.Encrypted) == 0 {
			b.held = nil
			break
		}
		if len(r.Encrypted) > 0 {
			// Redacted reasoning has no text delta: the bytes go whole.
			b.held = nil
			if err := e.open(ev.Index); err != nil {
				return nil, err
			}
			en := e.encoder()
			if err := e.reasoningDelta(en, b, "redactedContent", base64.StdEncoding.EncodeToString(r.Encrypted)); err != nil {
				return nil, err
			}
			if out, err = e.append(out, en); err != nil {
				return nil, err
			}
		} else {
			held := b.held
			b.held = nil
			for _, s := range held {
				if out, err = e.delta(out, ev.Index, pendingReasoning, s); err != nil {
					return nil, err
				}
			}
			if out, err = e.complete(out, ev.Index, pendingReasoning, r.Text, b.sent); err != nil {
				return nil, err
			}
			if err := e.open(ev.Index); err != nil {
				return nil, err
			}
			en := e.encoder()
			if err := e.reasoningDelta(en, b, "signature", string(r.Signature)); err != nil {
				return nil, err
			}
			if out, err = e.append(out, en); err != nil {
				return nil, err
			}
		}
		if b.open {
			if out, err = e.close(out, b); err != nil {
				return nil, err
			}
		}
	case fantasy.PartToolCall:
		c := p.ToolCall
		if c == nil {
			return nil, invalid("events", "tool call part has no tool call")
		}
		if c.Invalid {
			e.truncat, b.cut = true, true
		}
		if c.Name != "" {
			b.name = c.Name
		}
		full := string(c.Input)
		if c.Invalid {
			// The partial arguments as the model sent them.
			if raw, err := jsontext.AppendUnquote(nil, c.Input); err == nil {
				full = string(raw)
			}
		}
		// An empty input needs no delta: the client reads the stopped
		// block as input {} either way.
		if b.sent != 0 || full != "" && full != "{}" {
			if out, err = e.complete(out, ev.Index, pendingInput, full, b.sent); err != nil {
				return nil, err
			}
		}
		if !b.cut && b.open {
			if out, err = e.close(out, b); err != nil {
				return nil, err
			}
		}
	case fantasy.PartProvider:
		v := p.Provider
		if v == nil {
			return nil, invalid("events", "provider part has no provider")
		}
		// A provider part has no Converse output shape; one from another
		// API is not this API's to write, and this API's has no shape
		// either.
	default:
		// Unknown kinds carry no Converse output.
	}
	if e.pendingPart == ev.Index {
		e.pendingKind, e.pending = 0, e.pending[:0]
	}
	return out, nil
}

// complete streams the rest of full, the part's whole content at its end,
// past the sent bytes. A delta that ended inside a rune left its first bytes
// held: full has the whole rune, so the held bytes are dropped rather than
// written again ahead of it (a client would read a U+FFFD and a double).
func (e *StreamEncoder) complete(out [][]byte, part int, kind byte, full string, sent int) ([][]byte, error) {
	if e.pendingKind == kind && e.pendingPart == part && len(full) > sent {
		e.pendingKind, e.pending = 0, e.pending[:0]
	} else {
		var err error
		if out, err = e.flushPending(out); err != nil {
			return nil, err
		}
	}
	if len(full) > sent {
		return e.delta(out, part, kind, full[sent:])
	}
	return out, nil
}

// holdReasoning buffers a reasoning part's text delta. Nothing is written
// until the part's end decides whether the reasoning is this API's to send.
func (e *StreamEncoder) holdReasoning(part int, s string) ([][]byte, error) {
	b := e.blocks[part]
	if b == nil {
		return nil, invalid("events", "delta before its part start")
	}
	if b.kind != fantasy.PartReasoning {
		return nil, invalid("events", "reasoning delta on a "+b.kind.String()+" part")
	}
	if s != "" && !b.skip {
		b.held = append(b.held, s)
	}
	return nil, nil
}

// delta streams s as a delta of part. The tail of an incomplete rune is
// held for the next delta of the same part.
func (e *StreamEncoder) delta(out [][]byte, part int, kind byte, s string) ([][]byte, error) {
	if s == "" {
		return out, nil
	}
	b := e.blocks[part]
	if b == nil {
		return nil, invalid("events", "delta before its part start")
	}
	if b.kind != partKindOf(kind) {
		return nil, invalid("events", "delta kind does not match the "+b.kind.String()+" part")
	}
	if b.skip {
		return nil, nil
	}
	if e.pendingKind != 0 {
		if e.pendingKind == kind && e.pendingPart == part {
			s = string(e.pending) + s
		} else {
			var err error
			if out, err = e.flushPending(out); err != nil {
				return nil, err
			}
		}
	}
	head, tail := splitUTF8Tail(s)
	e.pendingKind, e.pending = 0, e.pending[:0]
	if tail != "" {
		e.pendingKind, e.pendingPart = kind, part
		e.pending = append(e.pending, tail...)
	}
	if head == "" {
		return nil, nil
	}
	if err := e.open(part); err != nil {
		return nil, err
	}
	en := e.encoder()
	if err := e.textDelta(en, b, kind, head); err != nil {
		return nil, err
	}
	b.sent += len(head)
	return e.append(out, en)
}

func (e *StreamEncoder) flushPending(out [][]byte) ([][]byte, error) {
	if e.pendingKind == 0 {
		return out, nil
	}
	kind, part, s := e.pendingKind, e.pendingPart, string(e.pending)
	e.pendingKind, e.pending = 0, e.pending[:0]
	return e.delta(out, part, kind, s)
}

// partKindOf maps a pending kind to its fantasy part kind.
func partKindOf(kind byte) fantasy.PartKind {
	if kind == pendingInput {
		return fantasy.PartToolCall
	}
	if kind == pendingReasoning {
		return fantasy.PartReasoning
	}
	return fantasy.PartText
}

// open gives part its contentBlockIndex, once; text and reasoning blocks
// open on their first delta.
func (e *StreamEncoder) open(part int) error {
	b := e.blocks[part]
	if b.open {
		return nil
	}
	b.open = true
	b.index = len(e.wire)
	e.wire = append(e.wire, b)
	return nil
}

// close writes contentBlockStop for an open block.
func (e *StreamEncoder) close(out [][]byte, b *streamBlock) ([][]byte, error) {
	b.open = false
	en := e.encoder()
	o := en.Object(nil)
	o.Int("contentBlockIndex", int64(b.index))
	o.End()
	return e.append(out, en)
}

// textDelta writes one contentBlockDelta carrying head.
func (e *StreamEncoder) textDelta(en *enc, b *streamBlock, kind byte, head string) error {
	o := en.Object(nil)
	o.Int("contentBlockIndex", int64(b.index))
	if !o.Name("delta") {
		o.End()
		return nil
	}
	d := en.Object(nil)
	switch kind {
	case pendingInput:
		if d.Name("toolUse") {
			t := en.Object(nil)
			t.StrAlways("input", head)
			t.End()
		}
	case pendingReasoning:
		if d.Name("reasoningContent") {
			t := en.Object(nil)
			t.StrAlways("text", head)
			t.End()
		}
	default:
		d.StrAlways("text", head)
	}
	d.End()
	o.End()
	return nil
}

// reasoningDelta writes a reasoningContent delta with one member, text,
// signature or base64 redactedContent.
func (e *StreamEncoder) reasoningDelta(en *enc, b *streamBlock, member, value string) error {
	o := en.Object(nil)
	o.Int("contentBlockIndex", int64(b.index))
	if o.Name("delta") {
		d := en.Object(nil)
		if d.Name("reasoningContent") {
			r := en.Object(nil)
			r.StrAlways(member, value)
			r.End()
		}
		d.End()
	}
	o.End()
	return nil
}

// Finish closes any block still open, writes messageStop, then metadata
// with the usage and, when asked, the trace. A tool call cut off forces
// max_tokens, whatever the finish says.
func (e *StreamEncoder) Finish(ev fantasy.Event) ([][]byte, error) {
	if err := e.ended(); err != nil {
		return nil, err
	}
	e.done = true // sticky from here: a write that fails is not retried
	var (
		out [][]byte
		err error
	)
	if out, err = e.flushPending(out); err != nil {
		return nil, err
	}
	if !e.started {
		e.started = true
		en := e.encoder()
		o := en.Object(nil)
		o.StrAlways("role", RoleAssistant)
		o.End()
		if out, err = e.append(out, en); err != nil {
			return nil, err
		}
	}
	for _, b := range e.wire {
		if b.open && !b.cut {
			var err error
			if out, err = e.close(out, b); err != nil {
				return nil, err
			}
		}
	}
	if ev.Usage != nil {
		e.usage = e.usage.Merge(*ev.Usage)
	}
	raw := ""
	if ev.Info != nil {
		raw = ev.Info.FinishRaw
	}
	stop := serverStop(ev.Finish, raw)
	if e.truncat {
		stop = StopMaxTokens
	}
	en := e.encoder()
	o := en.Object(nil)
	o.StrAlways("stopReason", stop)
	o.End()
	if out, err = e.append(out, en); err != nil {
		return nil, err
	}
	en = e.encoder()
	o = en.Object(nil)
	if o.Name("usage") {
		en.serverUsage(e.usage)
	}
	if e.opts.Trace && ev.Info != nil {
		if tr := ev.Info.Extra["trace"]; len(tr) > 0 && tr.Kind() == '{' && tr.IsValid() {
			o.Raw("trace", tr)
		}
	}
	o.End()
	return e.append(out, en)
}

// ended reports a stream that already ended, by an exception or metadata.
func (e *StreamEncoder) ended() error {
	if e.failed {
		return errStreamFailed
	}
	if e.done {
		return errStreamFinished
	}
	return nil
}

// Fail returns an exception payload and ends the stream. Later calls return
// an error without writing.
func (e *StreamEncoder) Fail(err error) ([]byte, error) {
	if err := e.ended(); err != nil {
		return nil, err
	}
	e.failed = true
	e.pendingKind, e.pending = 0, e.pending[:0]
	d, _ := serverError(err)
	en := e.encoder()
	o := en.Object(nil)
	o.StrAlways("message", d.Message)
	o.StrAlways("__type", d.Type)
	o.End()
	out, err2 := e.append(nil, en)
	if err2 != nil {
		return nil, err2
	}
	return out[0], nil
}

// splitUTF8Tail splits s before an incomplete trailing UTF-8 sequence, if
// any, so the caller can prepend the next delta's bytes.
func splitUTF8Tail(s string) (head, tail string) {
	n := len(s)
	if n == 0 || s[n-1] < 0x80 {
		return s, ""
	}
	for i := n - 1; i >= 0 && i >= n-4; i-- {
		b := s[i]
		if b < 0x80 {
			return s, ""
		}
		if b&0xC0 == 0x80 {
			continue
		}
		var need int
		switch {
		case b >= 0xF0 && b <= 0xF4:
			need = 4
		case b >= 0xE0:
			need = 3
		case b >= 0xC2:
			need = 2
		default:
			return s, ""
		}
		if n-i < need {
			for j := i + 1; j < n; j++ {
				if s[j]&0xC0 != 0x80 {
					return s, ""
				}
			}
			return s[:i], s[i:]
		}
		return s, ""
	}
	return s, ""
}
