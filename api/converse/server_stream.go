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

// StreamEvent is one ConverseStreamEvent with the eventstream header that
// names it: Type is the exact :event-type value (messageStart,
// contentBlockStart, contentBlockDelta, contentBlockStop, messageStop,
// metadata), or the :exception-type value of a Fail event, which a gateway
// frames with :message-type exception. Payload is the event's JSON. The
// label is the encoder's, not the caller's to guess from the payload: a
// text delta whose text is "role" or "start" is still a contentBlockDelta.
type StreamEvent struct {
	Type    string
	Payload []byte
}

// StreamEncoder turns fantasy events into ConverseStreamEvent payloads:
//
//	messageStart → contentBlockStart (tool calls only) →
//	contentBlockDelta… → contentBlockStop (one block per part) →
//	messageStop → metadata
//
// Each returned StreamEvent carries its :event-type label and one event's
// JSON; the eventstream framing is the caller's, as it is in the recorded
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
// arrives, so it is not replaced on the wire; each part holds its own tail,
// so interleaved parts complete their own runes. When the part's end brings
// its whole content, that content completes the rune and the held bytes are
// dropped.
//
// A tool call marked Invalid was cut off. Its partial arguments are sent
// once (even when they are exactly {}), the block gets no contentBlockStop
// and the message stops on max_tokens, which is how a client reads the call
// back as Invalid. The wire cannot carry a cut call beside a complete one:
// the max_tokens stop marks every call the client still holds as cut, so
// the encoder refuses that combination as an invalid event.
//
// The stream contract is enforced: a part starts once and ends once, and
// its deltas belong between them. An invalid event is sticky: Start, Event
// and Finish then return that error without writing, and only Fail still
// writes, the exception that ends the stream on the wire.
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
	// with an exception; invalid one broken by an invalid event, whose
	// error Start, Event and Finish return until Fail writes the exception.
	done     bool
	failed   bool
	invalid  error
	blocks   map[int]*streamBlock
	parts    []*streamBlock // in part-start order
	wire     []*streamBlock // in contentBlockIndex order, as they open
	truncat  bool           // a tool call marked Invalid was seen
	fullCall bool           // a complete (not Invalid) tool call was seen

	buf []byte // reused for each event's JSON
	en  enc    // reused encoder; its cache stays nil, its scratch persists
}

// streamBlock is the encoder's state for one fantasy part.
type streamBlock struct {
	kind fantasy.PartKind
	// skip marks a provider part, which has no Converse output shape.
	skip  bool
	part  int // the fantasy part index
	index int // the wire contentBlockIndex
	open  bool
	ended bool // the part's PartEnd was written
	cut   bool // a tool call marked Invalid: left open by design
	sent  int  // text, reasoning or input bytes written
	id    string
	name  string
	// held is a reasoning part's text deltas, written only at its end.
	held []string
	// pending holds the leading bytes of a rune cut at the end of this
	// part's last delta; its next delta completes them.
	pending []byte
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

// Start returns the messageStart event. Only the first Start writes one;
// later calls return the zero event while the stream is open.
func (e *StreamEncoder) Start(info fantasy.ResponseInfo) (StreamEvent, error) {
	se, err := e.start(info)
	return se, e.contract(err)
}

func (e *StreamEncoder) start(info fantasy.ResponseInfo) (StreamEvent, error) {
	if err := e.ended(); err != nil {
		return StreamEvent{}, err
	}
	if e.started {
		return StreamEvent{}, nil
	}
	e.started = true
	en := e.encoder()
	o := en.Object(nil)
	o.StrAlways("role", RoleAssistant)
	o.End()
	out, err := e.append(nil, EventMessageStart, en)
	if err != nil {
		return StreamEvent{}, err
	}
	return out[0], nil
}

// Event turns one fantasy event into zero or more labelled events, in
// order. EventFinish is Finish; EventUsage is held for metadata. An event
// that breaks the stream contract is an invalid event and ends the stream.
func (e *StreamEncoder) Event(ev fantasy.Event) ([]StreamEvent, error) {
	out, err := e.event(ev)
	if err != nil {
		return nil, e.contract(err)
	}
	return out, nil
}

func (e *StreamEncoder) event(ev fantasy.Event) ([]StreamEvent, error) {
	if err := e.ended(); err != nil {
		return nil, err
	}
	switch ev.Kind {
	case fantasy.EventStart:
		if ev.Info == nil {
			return nil, invalid("events", "start event has no response info")
		}
		se, err := e.start(*ev.Info)
		if err != nil || se.Payload == nil {
			return nil, err
		}
		return []StreamEvent{se}, nil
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
		return e.finish(ev)
	}
	return nil, nil
}

// contract makes an invalid event sticky: the parts already on the wire can
// no longer honour the stream contract, so Start, Event and Finish refuse
// until Fail writes the exception.
func (e *StreamEncoder) contract(err error) error {
	if err == nil || e.invalid != nil {
		return err
	}
	var fe *fantasy.Error
	if errors.As(err, &fe) && fe != nil && fe.Kind == fantasy.ErrInvalidRequest {
		e.invalid = err
	}
	return err
}

// encoder starts one event in the reused buffer.
func (e *StreamEncoder) encoder() *enc {
	e.en.B, e.en.Err = e.buf[:0], nil
	return &e.en
}

// append copies a built payload under its event-type label and keeps the
// buffer for the next event.
func (e *StreamEncoder) append(out []StreamEvent, typ string, en *enc) ([]StreamEvent, error) {
	if en.Err != nil {
		return nil, en.Err
	}
	out = append(out, StreamEvent{Type: typ, Payload: append([]byte(nil), en.B...)})
	e.buf = en.B[:0]
	return out, nil
}

// partStart records a part; a tool call opens its block and writes
// contentBlockStart at once, so its input deltas have a block to belong to.
func (e *StreamEncoder) partStart(ev fantasy.Event) ([]StreamEvent, error) {
	p := ev.Part
	if p == nil {
		return nil, invalid("events", "part start event has no part")
	}
	if _, ok := e.blocks[ev.Index]; ok {
		return nil, invalid("events", "part started twice")
	}
	b := &streamBlock{kind: p.Kind, part: ev.Index}
	e.blocks[ev.Index] = b
	e.parts = append(e.parts, b)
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
		return e.append(nil, EventContentBlockStart, en)
	case fantasy.PartProvider:
		// Converse has no provider-executed output block. A provider made by
		// another API is skipped; this API's has no shape either.
		b.skip = true
	}
	return nil, nil
}

// partEnd writes what the part's end adds, then contentBlockStop.
func (e *StreamEncoder) partEnd(ev fantasy.Event) ([]StreamEvent, error) {
	p := ev.Part
	if p == nil {
		return nil, invalid("events", "part end event has no part")
	}
	b := e.blocks[ev.Index]
	if b == nil {
		return nil, invalid("events", "part end before its part start")
	}
	if b.ended {
		return nil, invalid("events", "part ended twice")
	}
	var out []StreamEvent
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
			if out, err = e.append(out, EventContentBlockDelta, en); err != nil {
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
			if out, err = e.append(out, EventContentBlockDelta, en); err != nil {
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
			if e.fullCall {
				return nil, invalid("events", "a cut tool call cannot share a stream with a complete one: the max_tokens stop marks every held call cut")
			}
			e.truncat, b.cut = true, true
		} else {
			if e.truncat {
				return nil, invalid("events", "a complete tool call cannot share a stream with a cut one: the max_tokens stop marks every held call cut")
			}
			e.fullCall = true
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
		// block as input {} either way. A cut call's partial arguments go
		// out even when they are exactly {}: with no delta the client
		// would read an empty partial input instead of the model's.
		if b.sent != 0 || full != "" && (c.Invalid || full != "{}") {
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
	b.ended = true
	return out, nil
}

// complete streams the rest of full, the part's whole content at its end,
// past the sent bytes. A delta that ended inside a rune left its first bytes
// held: full has the whole rune, so the held bytes are dropped rather than
// written again ahead of it (a client would read a U+FFFD and a double).
func (e *StreamEncoder) complete(out []StreamEvent, part int, kind byte, full string, sent int) ([]StreamEvent, error) {
	if b := e.blocks[part]; len(b.pending) > 0 {
		if len(full) > sent {
			b.pending = b.pending[:0]
		} else {
			var err error
			if out, err = e.flush(out, part, kind); err != nil {
				return nil, err
			}
		}
	}
	if len(full) > sent {
		return e.delta(out, part, kind, full[sent:])
	}
	return out, nil
}

// holdReasoning buffers a reasoning part's text delta. Nothing is written
// until the part's end decides whether the reasoning is this API's to send.
func (e *StreamEncoder) holdReasoning(part int, s string) ([]StreamEvent, error) {
	b := e.blocks[part]
	if b == nil {
		return nil, invalid("events", "delta before its part start")
	}
	if b.ended {
		return nil, invalid("events", "delta after its part end")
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
// held on the part's own block for its next delta.
func (e *StreamEncoder) delta(out []StreamEvent, part int, kind byte, s string) ([]StreamEvent, error) {
	if s == "" {
		return out, nil
	}
	b := e.blocks[part]
	if b == nil {
		return nil, invalid("events", "delta before its part start")
	}
	if b.ended {
		return nil, invalid("events", "delta after its part end")
	}
	if b.kind != partKindOf(kind) {
		return nil, invalid("events", "delta kind does not match the "+b.kind.String()+" part")
	}
	if b.skip {
		return nil, nil
	}
	if len(b.pending) > 0 {
		s = string(b.pending) + s
		b.pending = b.pending[:0]
	}
	head, tail := splitUTF8Tail(s)
	if tail != "" {
		b.pending = append(b.pending, tail...)
	}
	if head == "" {
		return out, nil
	}
	if err := e.open(part); err != nil {
		return nil, err
	}
	en := e.encoder()
	if err := e.textDelta(en, b, kind, head); err != nil {
		return nil, err
	}
	b.sent += len(head)
	return e.append(out, EventContentBlockDelta, en)
}

// flush writes part's held rune tail as a delta, as it is: the stream ended
// before the rest of the rune arrived.
func (e *StreamEncoder) flush(out []StreamEvent, part int, kind byte) ([]StreamEvent, error) {
	b := e.blocks[part]
	if len(b.pending) == 0 {
		return out, nil
	}
	s := string(b.pending)
	b.pending = b.pending[:0]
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

// pendingKindOf maps a part kind to its delta kind.
func pendingKindOf(k fantasy.PartKind) byte {
	switch k {
	case fantasy.PartReasoning:
		return pendingReasoning
	case fantasy.PartToolCall:
		return pendingInput
	default:
		return pendingText
	}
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
func (e *StreamEncoder) close(out []StreamEvent, b *streamBlock) ([]StreamEvent, error) {
	b.open = false
	en := e.encoder()
	o := en.Object(nil)
	o.Int("contentBlockIndex", int64(b.index))
	o.End()
	return e.append(out, EventContentBlockStop, en)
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
func (e *StreamEncoder) Finish(ev fantasy.Event) ([]StreamEvent, error) {
	out, err := e.finish(ev)
	if err != nil {
		return nil, e.contract(err)
	}
	return out, nil
}

func (e *StreamEncoder) finish(ev fantasy.Event) ([]StreamEvent, error) {
	if err := e.ended(); err != nil {
		return nil, err
	}
	e.done = true // sticky from here: a write that fails is not retried
	var (
		out []StreamEvent
		err error
	)
	// Each part's held rune tail goes out before the blocks close.
	for _, b := range e.parts {
		if len(b.pending) > 0 {
			if out, err = e.flush(out, b.part, pendingKindOf(b.kind)); err != nil {
				return nil, err
			}
		}
	}
	if !e.started {
		e.started = true
		en := e.encoder()
		o := en.Object(nil)
		o.StrAlways("role", RoleAssistant)
		o.End()
		if out, err = e.append(out, EventMessageStart, en); err != nil {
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
	if out, err = e.append(out, EventMessageStop, en); err != nil {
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
	return e.append(out, EventMetadata, en)
}

// ended reports a stream that cannot take more events: failed by an
// exception, broken by an invalid event, or finished after metadata.
func (e *StreamEncoder) ended() error {
	switch {
	case e.failed:
		return errStreamFailed
	case e.invalid != nil:
		return e.invalid
	case e.done:
		return errStreamFinished
	}
	return nil
}

// Fail returns an exception event and ends the stream. Its Type is the
// eventstream :exception-type name (the HTTP exception name with its first
// letter lowercased, as Bedrock writes it); a gateway frames it with
// :message-type exception. It is the one call still allowed after an
// invalid event, since it is how the broken stream ends on the wire. Later
// calls return an error without writing.
func (e *StreamEncoder) Fail(err error) (StreamEvent, error) {
	if e.failed {
		return StreamEvent{}, errStreamFailed
	}
	if e.done {
		return StreamEvent{}, errStreamFinished
	}
	e.failed = true
	d, _ := serverError(err)
	en := e.encoder()
	o := en.Object(nil)
	o.StrAlways("message", d.Message)
	o.StrAlways("__type", d.Type)
	o.End()
	out, err2 := e.append(nil, exceptionType(d.Type), en)
	if err2 != nil {
		return StreamEvent{}, err2
	}
	return out[0], nil
}

// exceptionType is the eventstream :exception-type name of an HTTP
// exception name: Bedrock lowercases the first letter on the wire.
func exceptionType(name string) string {
	if name == "" || name[0] < 'A' || name[0] > 'Z' {
		return name
	}
	return string(name[0]+'a'-'A') + name[1:]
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
