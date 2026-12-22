package converse

import (
	"encoding/base64"
	"encoding/json/jsontext"
	"io"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/eventstream"
	"charm.land/fantasy/v2/internal/jsonw"
	"charm.land/fantasy/v2/internal/servercodec"
)

// StreamEncoder turns fantasy events into a ConverseStream reply:
//
//	messageStart → contentBlockStart (tool calls only) →
//	contentBlockDelta… → contentBlockStop (one block per part) →
//	messageStop → metadata
//
// Each event is one application/vnd.amazon.eventstream message, named by
// its :event-type header, written and flushed whole, which is what a client
// of converse-stream reads. Text and reasoning blocks have no start event
// and open on their first delta; a tool call's contentBlockStart carries
// its name and its toolUseId, generated when the call has none. A reasoning
// part's deltas are held until its end, since a client starts the part
// before its Reasoning, and therefore its producer and signature, is known.
// At the end the part is written only when it was made by this API
// (Reasoning.From) and carries a signature or encrypted data: another API's
// reasoning has no Converse shape, and unsigned reasoning is not accepted
// back. Redacted reasoning goes whole as a redactedContent delta; signed
// reasoning writes the held text deltas, then a signature delta. A part
// that ends with neither writes no block.
//
// A provider part has no Converse output shape: every one is left out,
// whichever API made it, and one ending without its Provider is an invalid
// event.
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
// back as Invalid. That stop also marks a complete call cut when nothing
// follows the call's contentBlockStop, so there an empty input delta of a cut
// call goes between the two, and complete and cut calls may come in any
// order.
//
// An event that breaks the stream contract (servercodec.Contract), or that
// cannot be encoded (a message over the eventstream size limit), is refused,
// and the refusal is sticky: Event then returns that error without writing,
// and only Fail still writes, the exception that ends the stream on the wire.
//
// EventFinish writes messageStop and then metadata with the usage; after it,
// as after Fail or a failed write, which may have left part of a message
// behind, Event and Fail return an error without writing. EventKeepalive has
// no ConverseStream event and writes nothing.
type StreamEncoder struct {
	w     io.Writer
	flush servercodec.Flusher

	usage   fantasy.Usage
	started bool
	// state marks a finished stream, after metadata, or a failed one that
	// ended with an exception.
	state    servercodec.State
	contract servercodec.Contract
	blocks   map[int]*streamBlock
	next     int // the next contentBlockIndex, given as blocks open
	// cut is the block of a tool call marked Invalid, nil when none was.
	cut *streamBlock
	// toolStopped reports that the last message written was a tool call's
	// contentBlockStop.
	toolStopped bool

	en    enc    // builds each event's JSON, its buffer reused
	frame []byte // reused for each event's message
}

// streamBlock is the encoder's state for one fantasy part.
type streamBlock struct {
	kind  fantasy.PartKind
	index int // the wire contentBlockIndex
	open  bool
	sent  int // text, reasoning or input bytes written
	// held is a reasoning part's text deltas, written only at its end.
	held []string
	// carry holds the leading bytes of a rune cut at the end of the part's
	// last delta, for its next delta to complete. Each part carries its own,
	// so interleaved parts never mix runes.
	carry servercodec.Carry
}

// NewStreamEncoder returns a server-side ConverseStream encoder writing
// eventstream messages to w.
func NewStreamEncoder(w io.Writer, _ EncodeOptions) *StreamEncoder {
	return &StreamEncoder{w: w, flush: servercodec.NewFlusher(w), blocks: make(map[int]*streamBlock), en: enc{Enc: jsonw.Enc{B: make([]byte, 0, 256)}}}
}

// start writes messageStart, once.
func (e *StreamEncoder) start() error {
	if e.started {
		return nil
	}
	e.started = true
	o := e.object()
	o.StrAlways("role", RoleAssistant)
	o.End()
	return e.commit(EventMessageStart)
}

// Event writes one fantasy event, or records usage for the finish.
func (e *StreamEncoder) Event(ev fantasy.Event) error {
	if err := e.contract.Check(API, e.state, &ev); err != nil {
		return err
	}
	err := e.event(ev) // first: it may change e.state
	return e.contract.Latch(e.state, err)
}

func (e *StreamEncoder) event(ev fantasy.Event) error {
	switch ev.Kind {
	case fantasy.EventStart:
		return e.start()
	case fantasy.EventPartStart:
		return e.partStart(ev)
	case fantasy.EventPartEnd:
		return e.partEnd(ev)
	case fantasy.EventTextDelta:
		return e.delta(e.blocks[ev.Index], ev.Delta)
	case fantasy.EventReasoningDelta:
		// Held until the part's end decides whether the reasoning is this
		// API's to send.
		if b := e.blocks[ev.Index]; ev.Delta != "" {
			b.held = append(b.held, ev.Delta)
		}
	case fantasy.EventToolInputDelta:
		return e.delta(e.blocks[ev.Index], ev.Delta)
	case fantasy.EventUsage:
		if ev.Usage != nil {
			e.usage = e.usage.Merge(*ev.Usage)
		}
	case fantasy.EventFinish:
		return e.finish(ev)
	}
	return nil
}

// object starts one event's JSON in the reused buffer; commit writes it.
func (e *StreamEncoder) object() jsonw.Obj {
	e.en.B, e.en.Err = e.en.B[:0], nil
	return e.en.Object(nil)
}

// commit writes the JSON built since object as the event typ.
func (e *StreamEncoder) commit(typ string) error { return e.write(eventstream.Event, typ) }

// write frames the JSON built since object as one message and flushes it. A
// failed write ends the stream: part of a message may already be out, and a
// client could not find the start of the next one.
func (e *StreamEncoder) write(kind eventstream.Kind, typ string) error {
	if e.en.Err != nil {
		return e.en.Err
	}
	e.toolStopped = false
	var err error
	if e.frame, err = eventstream.Append(e.frame[:0], kind, typ, e.en.B); err != nil {
		return err
	}
	if _, err = e.w.Write(e.frame); err == nil {
		err = e.flush.Flush()
	}
	if err != nil {
		e.state = servercodec.Failed
	}
	return err
}

// partStart records a part; a tool call opens its block and writes
// contentBlockStart at once, so its input deltas have a block to belong to.
func (e *StreamEncoder) partStart(ev fantasy.Event) error {
	p := ev.Part
	b := &streamBlock{kind: p.Kind}
	e.blocks[ev.Index] = b
	if p.Kind != fantasy.PartToolCall {
		return nil
	}
	e.open(b)
	o := e.object()
	o.Int("contentBlockIndex", int64(b.index))
	if o.Name("start") {
		so := e.en.Object(nil)
		if so.Name("toolUse") {
			to := e.en.Object(nil)
			to.StrAlways("toolUseId", servercodec.NewID("tooluse_", p.ToolCall.ID, false))
			to.StrAlways("name", p.ToolCall.Name)
			to.End()
		}
		so.End()
	}
	o.End()
	return e.commit(EventContentBlockStart)
}

// partEnd writes what the part's end adds, then contentBlockStop.
func (e *StreamEncoder) partEnd(ev fantasy.Event) error {
	p, b := ev.Part, e.blocks[ev.Index]
	switch p.Kind {
	case fantasy.PartText:
		if err := e.rest(b, p.Text); err != nil {
			return err
		}
	case fantasy.PartReasoning:
		r := p.Reasoning
		// The producer and the signature or encrypted data are known only
		// now: another API's reasoning, or unsigned reasoning, writes no
		// block, the held deltas included.
		if !r.From(API, "") || len(r.Signature) == 0 && len(r.Encrypted) == 0 {
			b.held = nil
			break
		}
		held := b.held
		b.held = nil
		member, value := "signature", string(r.Signature)
		if len(r.Encrypted) > 0 {
			// Redacted reasoning has no text delta: the bytes go whole.
			member, value = "redactedContent", base64.StdEncoding.EncodeToString(r.Encrypted)
		} else {
			for _, s := range held {
				if err := e.delta(b, s); err != nil {
					return err
				}
			}
			if err := e.rest(b, r.Text); err != nil {
				return err
			}
		}
		e.open(b)
		if err := e.blockDelta(b, "reasoningContent", member, value); err != nil {
			return err
		}
	case fantasy.PartToolCall:
		c := p.ToolCall
		if c.Invalid {
			e.cut = b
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
			if err := e.rest(b, full); err != nil {
				return err
			}
		}
	case fantasy.PartProvider:
		// A provider part has no Converse output shape, whoever made it.
		if p.Provider == nil {
			return invalid("events", "provider part has no provider")
		}
	}
	if !b.open || p.Kind == fantasy.PartToolCall && p.ToolCall.Invalid {
		return nil // no block, or a cut one, left open by design
	}
	o := e.object()
	o.Int("contentBlockIndex", int64(b.index))
	o.End()
	err := e.commit(EventContentBlockStop)
	e.toolStopped = p.Kind == fantasy.PartToolCall
	return err
}

// rest streams the rest of full, the part's whole content at its end, past
// the sent bytes. A delta that ended inside a rune left its first bytes
// held: full has the whole rune, so the held bytes are dropped rather than
// written again ahead of it (a client would read a U+FFFD and a double).
// When full does not complete the rune, the held bytes go out as they are, and
// so does a rune full itself ends inside: no later delta can complete it.
func (e *StreamEncoder) rest(b *streamBlock, full string) error {
	sent := b.sent
	if held := b.carry.Complete(full, sent); held != "" {
		if err := e.emitDelta(b, held); err != nil {
			return err
		}
	}
	if len(full) > sent {
		return e.emitDelta(b, full[sent:])
	}
	return nil
}

// delta streams s as a delta of b. The tail of an incomplete rune is held on
// the part's own carry for its next delta to complete, so interleaved parts
// never mix their runes.
func (e *StreamEncoder) delta(b *streamBlock, s string) error {
	head := b.carry.Push(s)
	if head == "" {
		return nil
	}
	return e.emitDelta(b, head)
}

// emitDelta writes head as a delta of b, opening it. head is not pushed
// through the carry again: it is either whole runes or held bytes going out
// as they are.
func (e *StreamEncoder) emitDelta(b *streamBlock, head string) error {
	e.open(b)
	b.sent += len(head)
	switch b.kind {
	case fantasy.PartToolCall:
		return e.blockDelta(b, "toolUse", "input", head)
	case fantasy.PartReasoning:
		return e.blockDelta(b, "reasoningContent", "text", head)
	}
	return e.blockDelta(b, "", "text", head)
}

// open gives b its contentBlockIndex, once; text and reasoning blocks open
// on their first delta.
func (e *StreamEncoder) open(b *streamBlock) {
	if !b.open {
		b.open = true
		b.index = e.next
		e.next++
	}
}

// blockDelta writes one contentBlockDelta of b whose delta is
// {member: value}, under the union member union unless it is "".
func (e *StreamEncoder) blockDelta(b *streamBlock, union, member, value string) error {
	o := e.object()
	o.Int("contentBlockIndex", int64(b.index))
	if o.Name("delta") {
		d := e.en.Object(nil)
		if union == "" {
			d.StrAlways(member, value)
		} else if d.Name(union) {
			u := e.en.Object(nil)
			u.StrAlways(member, value)
			u.End()
		}
		d.End()
	}
	o.End()
	return e.commit(EventContentBlockDelta)
}

// finish writes messageStop, then metadata with the usage. A tool call cut
// off forces max_tokens, whatever the finish says.
func (e *StreamEncoder) finish(ev fantasy.Event) error {
	e.state = servercodec.Finished // sticky from here: a write that fails is not retried
	if err := e.start(); err != nil {
		return err
	}
	if ev.Usage != nil {
		e.usage = e.usage.Merge(*ev.Usage)
	}
	raw := ""
	if ev.Info != nil {
		raw = ev.Info.FinishRaw
	}
	stop := serverStop(ev.Finish, raw)
	if e.cut != nil {
		stop = StopMaxTokens
		// Right after a call's contentBlockStop, max_tokens would mark
		// that call cut: an empty delta of the cut one says it was whole.
		if e.toolStopped {
			if err := e.blockDelta(e.cut, "toolUse", "input", ""); err != nil {
				return err
			}
		}
	}
	o := e.object()
	o.StrAlways("stopReason", stop)
	o.End()
	if err := e.commit(EventMessageStop); err != nil {
		return err
	}
	o = e.object()
	if o.Name("usage") {
		e.en.serverUsage(e.usage)
	}
	o.End()
	return e.commit(EventMetadata)
}

// Fail writes an exception message, with :message-type exception, and ends
// the stream. Its :exception-type is the HTTP exception name with its first
// letter lowercased, as Bedrock writes it. It is the one call still allowed
// after an invalid event, since it is how the broken stream ends on the
// wire. Later calls return an error without writing.
func (e *StreamEncoder) Fail(err error) error {
	if ended := e.state.Err(API); ended != nil {
		return ended
	}
	e.state = servercodec.Failed
	d, _ := serverError(err)
	o := e.object()
	o.StrAlways("message", d.Message)
	o.StrAlways("__type", d.Type)
	o.End()
	return e.write(eventstream.Exception, exceptionType(d.Type))
}

// Flush flushes the underlying writer when it supports either Flush() or
// Flush() error. Every event is already flushed as it is written. A failed
// flush ends the stream, as a failed write does.
func (e *StreamEncoder) Flush() error {
	err := e.flush.Flush()
	if err != nil {
		e.state = servercodec.Failed
	}
	return err
}

// exceptionType is the eventstream :exception-type name of an HTTP
// exception name: Bedrock lowercases the first letter on the wire.
func exceptionType(name string) string {
	if name == "" || name[0] < 'A' || name[0] > 'Z' {
		return name
	}
	return string(name[0]+'a'-'A') + name[1:]
}
