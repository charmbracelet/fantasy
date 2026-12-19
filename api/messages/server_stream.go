package messages

import (
	"encoding/json/jsontext"
	"errors"
	"io"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonw"
	"charm.land/fantasy/v2/sse"
)

// StreamOptions configures a server-side stream encoder.
type StreamOptions struct {
	// Usage repeats the input and cache counters, as last reported, in the
	// usage of the final message_delta. Off, message_delta carries the
	// output tokens only, as the API sends them; the input counters are in
	// message_start either way.
	Usage bool
	// ID is the response id. It overrides the id of Start's info and the
	// generated one.
	ID string
	// Model is the model the reply reports. It overrides the model of
	// Start's info.
	Model string
}

// StreamEncoder turns fantasy events into a Messages event stream, the
// shape a gateway answers a streaming request with:
//
//	message_start → content_block_start → content_block_delta… →
//	content_block_stop (one block per part) → message_delta → message_stop
//
// message_start is held until the first output, so the input usage that
// follows EventStart is in it, where the API's clients read it. A block is
// opened by its first delta or by its part's end; a reasoning part's block
// opens only at its end, when its held deltas are written. A part that ends
// with nothing to say (an empty text part) writes no block. thinking_delta,
// signature_delta and input_json_delta carry a reasoning part, a tool
// call's arguments and its signature; redacted thinking and a provider
// block (server tool use and results) go whole in content_block_start.
// A tool call marked Invalid was cut off: its partial input is sent as
// input_json_delta, the block gets no content_block_stop and the message
// stops on max_tokens, which is how the API reports a call it cut, and how
// the client reads one back as Invalid.
//
// A rune split across two deltas of one part is held until the rest
// arrives, so it is not replaced on the wire; when the part's end brings
// its whole content, that content completes the rune and the held bytes
// are dropped.
//
// A reasoning part's deltas are held until the part's end, since a client
// starts a reasoning part before its Reasoning, and so its producer and
// signature, is known. At the end the part is written only when it was made
// by this API (Reasoning.From with the API) and carries a signature or
// encrypted data: a Gemini thought or an OpenAI encrypted item has no
// Messages shape, and its block would be read back as this API's own.
// Redacted thinking goes whole in content_block_start, the text it may also
// carry dropped, as the client converter sends it; signed thinking writes
// the held thinking_delta(s), then signature_delta. A part that ends with
// neither a signature nor encrypted data writes no block, since the API
// rejects unsigned thinking: unsigned text is not written either. A
// provider part is decided at its start, as a client's is, and written only
// when Provider.From with the API.
//
// EventKeepalive is written as a ping event. A ping that arrives while a
// reasoning part is held is written when that part's block opens, right
// after its content_block_start, as a ping held for any other part is; if
// the part writes no block it stays held for the next block or the finish.
// Finish writes message_stop and
// ends the stream: after it, as after Fail, Start, Event, Finish and Fail
// return an error without writing. Flush still flushes.
type StreamEncoder struct {
	opts    StreamOptions
	sse     *sse.Writer
	id      string
	model   string
	usage   fantasy.Usage
	started bool
	// done marks a finished stream, after message_stop.
	done bool
	// blocks maps a fantasy part index to its wire block.
	blocks    map[int]*serverBlock
	nextBlock int
	// unopened counts parts whose block is not written yet, and ping holds
	// a keepalive that arrived meanwhile: written right after that block
	// opens, where the client's keepalive sat in the stream.
	unopened int
	holdPing bool
	// startUsage is the usage message_start carried. Server tools run more
	// than one pass, and the later message_delta reports the input tokens
	// of all of them, so the final usage is written in full when it grew.
	startUsage Usage
	// truncated marks a tool call cut off by max tokens.
	truncated bool
	// pending holds the bytes of an incomplete UTF-8 sequence between
	// deltas of one part.
	pendingKind byte
	pendingPart int
	pending     []byte
	failed      bool
	buf         []byte // reused for each event's JSON
	// en writes every event into buf. One encoder for the stream, since a
	// fresh one per event is heap-allocated: jsonw.Obj points back at it.
	en       *enc
	flusher  interface{ Flush() }
	flushErr interface{ Flush() error }
}

// serverBlock is the encoder's state for one fantasy part.
type serverBlock struct {
	kind fantasy.PartKind
	// skip marks a provider part another producer made: no block is
	// written for it, whatever its deltas or end carry.
	skip  bool
	index int // wire block index, set when the block opens
	open  bool
	sent  int // text, thinking or input bytes written
	sig   int // signature bytes written
	id    string
	name  string
	data  string         // redacted thinking
	raw   jsontext.Value // a provider block, as it was
	// held is a reasoning part's text deltas, written only at its end,
	// where the producer and the signature or encrypted data are known.
	held []string
}

const (
	pendingText byte = iota + 1
	pendingThinking
	pendingInput
)

var errStreamFailed = errors.New("messages: stream already failed")

var errStreamFinished = errors.New("messages: stream already finished")

// NewStreamEncoder returns a server-side SSE encoder over w. A nil ID is
// taken from Start's info, or generated.
func NewStreamEncoder(w io.Writer, opts StreamOptions) *StreamEncoder {
	e := &StreamEncoder{opts: opts, id: opts.ID, model: opts.Model, sse: sse.NewWriter(w), blocks: make(map[int]*serverBlock), buf: make([]byte, 0, 256), en: new(enc)}
	e.flusher, _ = w.(interface{ Flush() })
	e.flushErr, _ = w.(interface{ Flush() error })
	if e.id == "" {
		e.id = newServerID("")
	}
	return e
}

// Start records the response's id and model. Nothing is written until the
// first output, so that the input usage which follows is in message_start.
func (e *StreamEncoder) Start(info fantasy.ResponseInfo) error {
	if err := e.ended(); err != nil {
		return err
	}
	if e.opts.ID == "" && info.ID != "" {
		e.id = info.ID
	}
	if e.opts.Model == "" {
		e.model = info.Model
	}
	return nil
}

// Event writes one fantasy event, or records usage for Finish.
func (e *StreamEncoder) Event(ev fantasy.Event) error {
	if err := e.ended(); err != nil {
		return err
	}
	switch ev.Kind {
	case fantasy.EventStart:
		if ev.Info == nil {
			return invalid("events", "start event has no response info")
		}
		return e.Start(*ev.Info)
	case fantasy.EventUsage:
		if ev.Usage != nil {
			e.usage = e.usage.Merge(*ev.Usage)
		}
	case fantasy.EventKeepalive:
		if e.unopened > 0 {
			e.holdPing = true
			return nil
		}
		return e.writePing()
	case fantasy.EventTextDelta:
		return e.delta(ev.Index, pendingText, ev.Delta)
	case fantasy.EventReasoningDelta:
		return e.holdReasoning(ev.Index, ev.Delta)
	case fantasy.EventToolInputDelta:
		return e.delta(ev.Index, pendingInput, ev.Delta)
	case fantasy.EventPartStart:
		return e.partStart(ev)
	case fantasy.EventPartEnd:
		return e.partEnd(ev)
	case fantasy.EventFinish:
		return e.Finish(ev)
	}
	return nil
}

const pingEvent = `{"type":"ping"}`

// start writes message_start, once.
func (e *StreamEncoder) start() error {
	if e.started {
		return nil
	}
	e.started = true
	u := serverUsage(e.usage)
	e.startUsage = u
	en := e.encoder()
	o := en.Object(nil)
	o.StrAlways("type", EventMessageStart)
	if o.Name("message") {
		en.streamMessage(e.id, e.model, &u)
	}
	o.End()
	return e.commit(EventMessageStart, en)
}

// streamMessage writes the message of message_start: the header, no
// content, and the usage known so far.
func (e *enc) streamMessage(id, model string, u *Usage) {
	o := e.Object(nil)
	o.StrAlways("id", id)
	o.StrAlways("type", "message")
	o.StrAlways("role", "assistant")
	o.StrAlways("model", model)
	if o.Name("content") {
		e.B = append(e.B, '[', ']')
	}
	if o.Name("stop_reason") {
		e.B = append(e.B, "null"...)
	}
	if o.Name("stop_sequence") {
		e.B = append(e.B, "null"...)
	}
	if o.Name("usage") {
		e.usage(u, true)
	}
	o.End()
}

// partStart records the part and the identity of a tool call.
func (e *StreamEncoder) partStart(ev fantasy.Event) error {
	p := ev.Part
	if p == nil {
		return invalid("events", "part start event has no part")
	}
	b := &serverBlock{kind: p.Kind}
	switch p.Kind {
	case fantasy.PartToolCall:
		if p.ToolCall == nil {
			return invalid("events", "tool call part has no tool call")
		}
		b.id, b.name = p.ToolCall.ID, p.ToolCall.Name
	case fantasy.PartProvider:
		if p.Provider != nil && !p.Provider.From(API, "") {
			b.skip = true
		}
	}
	e.blocks[ev.Index] = b
	e.unopened++
	return nil
}

// partEnd writes what the part's end adds: the text, signature or input not
// yet streamed, then content_block_stop.
func (e *StreamEncoder) partEnd(ev fantasy.Event) error {
	err := e.endPart(ev)
	if err == nil && !e.blocks[ev.Index].open {
		e.unopened-- // nothing was written for this part: a held ping is due
	}
	// The part is over: a rune still held cannot be completed.
	if e.pendingPart == ev.Index {
		e.pendingKind, e.pending = 0, e.pending[:0]
	}
	return err
}

func (e *StreamEncoder) endPart(ev fantasy.Event) error {
	p := ev.Part
	if p == nil {
		return invalid("events", "part end event has no part")
	}
	b := e.blocks[ev.Index]
	if b == nil {
		return invalid("events", "part end before its part start")
	}
	i := ev.Index
	if b.skip {
		return nil
	}
	switch p.Kind {
	case fantasy.PartText:
		if err := e.complete(i, pendingText, p.Text, b.sent); err != nil {
			return err
		}
		if !b.open {
			return nil // nothing was said: no block
		}
		for a := range p.Annotations {
			if c := &p.Annotations[a]; c.From(API, "") && len(c.Raw) > 0 {
				if err := e.citation(i, c.Raw); err != nil {
					return err
				}
			}
		}
	case fantasy.PartReasoning:
		r := p.Reasoning
		if r == nil {
			return invalid("events", "reasoning part has no reasoning")
		}
		// The producer and the signature or encrypted data are known only
		// now: another API's reasoning, or unsigned thinking, writes no
		// block, the held deltas included (see StreamEncoder).
		if !r.From(API, "") || len(r.Signature) == 0 && len(r.Encrypted) == 0 {
			b.held = nil
			return nil
		}
		if len(r.Encrypted) > 0 {
			// Redacted thinking has no delta type: it goes whole in the
			// block's start, and replaces the text (the client converter
			// sends the data alone).
			b.held = nil
			b.data = string(r.Encrypted)
			if err := e.open(i); err != nil {
				return err
			}
		} else {
			held := b.held
			b.held = nil
			for _, s := range held {
				if err := e.delta(i, pendingThinking, s); err != nil {
					return err
				}
			}
			if err := e.complete(i, pendingThinking, r.Text, b.sent); err != nil {
				return err
			}
			if s := string(r.Signature); len(s) > b.sig {
				if err := e.open(i); err != nil {
					return err
				}
				if err := e.deltaEvent(i, DeltaSignature, "signature", s[b.sig:]); err != nil {
					return err
				}
				b.sig = len(s)
			}
		}
		if !b.open && b.data == "" {
			return nil // nothing to send: no signature, no data, no text
		}
	case fantasy.PartToolCall:
		c := p.ToolCall
		if c == nil {
			return invalid("events", "tool call part has no tool call")
		}
		b.id, b.name = c.ID, c.Name
		full := string(c.Input)
		if c.Invalid {
			// The partial arguments as the model sent them: what was
			// streamed, plus what the part kept.
			e.truncated = true
			if raw, err := jsontext.AppendUnquote(nil, c.Input); err == nil {
				full = string(raw)
			}
		}
		if err := e.complete(i, pendingInput, full, b.sent); err != nil {
			return err
		}
		if c.Invalid {
			// No content_block_stop: the API leaves a block it cut open, and
			// the client reads that as a call that is Invalid.
			return e.open(i)
		}
		if err := e.open(i); err != nil {
			return err
		}
	case fantasy.PartProvider:
		if v := p.Provider; v == nil || !v.From(API, "") || !isObject(v.Data) {
			return nil // another API's block, or nothing to carry
		}
		b.raw = p.Provider.Data
		if err := e.open(i); err != nil {
			return err
		}
	default:
		return nil
	}
	return e.close(i)
}

// complete streams the rest of full, the part's whole content at its end,
// past the sent bytes. A delta that ended inside a rune left its first bytes
// held: full has the whole rune, so the held bytes are dropped rather than
// written again ahead of it (the client would read a U+FFFD and a double).
func (e *StreamEncoder) complete(part int, kind byte, full string, sent int) error {
	if e.pendingKind == kind && e.pendingPart == part && len(full) > sent {
		e.pendingKind, e.pending = 0, e.pending[:0]
	} else if err := e.flushPending(); err != nil {
		return err
	}
	if len(full) > sent {
		return e.delta(part, kind, full[sent:])
	}
	return nil
}

// holdReasoning buffers a reasoning part's text delta. Nothing is written
// until the part's end decides whether the reasoning is this API's to send.
func (e *StreamEncoder) holdReasoning(part int, s string) error {
	if s == "" {
		return nil
	}
	b := e.blocks[part]
	if b == nil {
		return invalid("events", "delta before its part start")
	}
	if b.skip {
		return nil
	}
	b.held = append(b.held, s)
	return nil
}

// delta streams s as a delta of part. The tail of an incomplete rune is
// held for the next delta of the same part.
func (e *StreamEncoder) delta(part int, kind byte, s string) error {
	if s == "" {
		return nil
	}
	if e.blocks[part] == nil {
		return invalid("events", "delta before its part start")
	}
	if e.blocks[part].skip {
		return nil
	}
	if e.pendingKind != 0 {
		if e.pendingKind == kind && e.pendingPart == part {
			s = string(e.pending) + s
		} else if err := e.flushPending(); err != nil {
			return err
		}
	}
	head, tail := splitUTF8Tail(s)
	e.pendingKind, e.pending = 0, e.pending[:0]
	if tail != "" {
		e.pendingKind, e.pendingPart = kind, part
		e.pending = append(e.pending, tail...)
	}
	if head == "" {
		return nil
	}
	typ, field := DeltaText, "text"
	switch kind {
	case pendingThinking:
		typ, field = DeltaThinking, "thinking"
	case pendingInput:
		typ, field = DeltaInputJSON, "partial_json"
	}
	if err := e.open(part); err != nil {
		return err
	}
	if err := e.deltaEvent(part, typ, field, head); err != nil {
		return err
	}
	e.blocks[part].sent += len(head)
	return nil
}

func (e *StreamEncoder) flushPending() error {
	if e.pendingKind == 0 {
		return nil
	}
	kind, part, s := e.pendingKind, e.pendingPart, string(e.pending)
	e.pendingKind, e.pending = 0, e.pending[:0]
	return e.delta(part, kind, s)
}

// open writes content_block_start for part, once.
func (e *StreamEncoder) open(part int) error {
	if err := e.start(); err != nil {
		return err
	}
	b := e.blocks[part]
	if b.open {
		return nil
	}
	b.open = true
	e.unopened--
	b.index, e.nextBlock = e.nextBlock, e.nextBlock+1
	cb := ContentBlock{Type: BlockText}
	switch b.kind {
	case fantasy.PartReasoning:
		if b.data != "" {
			cb = ContentBlock{Type: BlockRedactedThinking, Data: b.data}
		} else {
			cb = ContentBlock{Type: BlockThinking}
		}
	case fantasy.PartToolCall:
		cb = ContentBlock{Type: BlockToolUse, ID: b.id, Name: b.name, Input: jsontext.Value("{}")}
	case fantasy.PartProvider:
		// Written verbatim, its own type member included.
		cb = ContentBlock{Raw: b.raw}
	}
	en := e.encoder()
	o := en.Object(nil)
	o.StrAlways("type", EventContentBlockStart)
	o.Int("index", int64(b.index))
	if o.Name("content_block") {
		en.block(&cb)
	}
	o.End()
	if err := e.commit(EventContentBlockStart, en); err != nil {
		return err
	}
	if e.holdPing {
		e.holdPing = false
		return e.writePing()
	}
	return nil
}

// ping writes a keepalive, after message_start when that is still due.
func (e *StreamEncoder) writePing() error {
	if err := e.start(); err != nil {
		return err
	}
	return e.write(e.sse.Event(EventPing, []byte(pingEvent)))
}

// close writes content_block_stop for an open part.
func (e *StreamEncoder) close(part int) error {
	if !e.blocks[part].open {
		return nil
	}
	return e.indexed(part, EventContentBlockStop)
}

// indexed writes {"type":typ,"index":n}.
func (e *StreamEncoder) indexed(part int, typ string) error {
	en := e.encoder()
	o := en.Object(nil)
	o.StrAlways("type", typ)
	o.Int("index", int64(e.blocks[part].index))
	o.End()
	return e.commit(typ, en)
}

// deltaEvent writes one typed delta of part.
func (e *StreamEncoder) deltaEvent(part int, typ, field, s string) error {
	en := e.encoder()
	o := en.Object(nil)
	o.StrAlways("type", EventContentBlockDelta)
	o.Int("index", int64(e.blocks[part].index))
	if o.Name("delta") {
		d := en.Object(nil)
		d.StrAlways("type", typ)
		d.StrAlways(field, s)
		d.End()
	}
	o.End()
	return e.commit(EventContentBlockDelta, en)
}

// citation writes a citations_delta.
func (e *StreamEncoder) citation(part int, raw jsontext.Value) error {
	en := e.encoder()
	o := en.Object(nil)
	o.StrAlways("type", EventContentBlockDelta)
	o.Int("index", int64(e.blocks[part].index))
	if o.Name("delta") {
		d := en.Object(nil)
		d.StrAlways("type", DeltaCitations)
		if d.Name("citation") {
			en.Raw(raw)
		}
		d.End()
	}
	o.End()
	return e.commit(EventContentBlockDelta, en)
}

// Finish writes message_delta, with the stop reason and the output usage,
// then message_stop. A tool call cut off forces max_tokens, whatever the
// finish says.
func (e *StreamEncoder) Finish(ev fantasy.Event) error {
	if err := e.ended(); err != nil {
		return err
	}
	if err := e.flushPending(); err != nil {
		return err
	}
	if err := e.start(); err != nil {
		return err
	}
	if ev.Usage != nil {
		e.usage = e.usage.Merge(*ev.Usage)
	}
	if e.holdPing {
		e.holdPing = false
		if err := e.writePing(); err != nil {
			return err
		}
	}
	raw := ""
	if ev.Info != nil {
		raw = ev.Info.FinishRaw
	}
	stop := serverStop(ev.Finish, raw)
	if e.truncated {
		stop = "max_tokens"
	}
	u := serverUsage(e.usage)
	// The output tokens are what message_delta usually adds; the input
	// counters are repeated when asked for, or when server tools made the
	// total input grow after message_start.
	fixed := e.opts.Usage || u.InputTokens != e.startUsage.InputTokens || u.CacheCreationInputTokens != e.startUsage.CacheCreationInputTokens || u.CacheReadInputTokens != e.startUsage.CacheReadInputTokens
	en := e.encoder()
	o := en.Object(nil)
	o.StrAlways("type", EventMessageDelta)
	if o.Name("delta") {
		d := en.Object(nil)
		if d.Name("stop_reason") {
			en.B = jsonw.AppendQuote(en.B, stop)
		}
		if d.Name("stop_sequence") {
			en.B = append(en.B, "null"...)
		}
		d.End()
	}
	if o.Name("usage") {
		en.usage(&u, fixed)
	}
	o.End()
	if err := e.commit(EventMessageDelta, en); err != nil {
		return err
	}
	e.done = true // sticky from here: a write that fails is not retried
	en = e.encoder()
	o = en.Object(nil)
	o.StrAlways("type", EventMessageStop)
	o.End()
	return e.commit(EventMessageStop, en)
}

// ended reports a stream that already ended, by an error or message_stop.
func (e *StreamEncoder) ended() error {
	if e.failed {
		return errStreamFailed
	}
	if e.done {
		return errStreamFinished
	}
	return nil
}

// Fail writes an error event. It writes no message_stop, so the client
// reports the error; the encoder stays failed, and later calls write
// nothing.
func (e *StreamEncoder) Fail(err error) error {
	if err := e.ended(); err != nil {
		return err
	}
	e.failed = true
	e.pendingKind, e.pending = 0, e.pending[:0]
	if e.holdPing {
		e.holdPing = false
		if err := e.writePing(); err != nil {
			return err
		}
	}
	d, _ := serverError(err)
	en := e.encoder()
	o := en.Object(nil)
	o.StrAlways("type", EventError)
	if o.Name("error") {
		eo := en.Object(nil)
		eo.StrAlways("type", d.Type)
		eo.StrAlways("message", d.Message)
		eo.End()
	}
	o.End()
	return e.commit(EventError, en)
}

// Flush flushes the underlying writer when it has a Flush method.
func (e *StreamEncoder) Flush() error {
	if e.flushErr != nil {
		return e.flushErr.Flush()
	}
	if e.flusher != nil {
		e.flusher.Flush()
	}
	return nil
}

// encoder starts one event in the reused buffer.
func (e *StreamEncoder) encoder() *enc {
	e.buf = e.buf[:0]
	e.en.B, e.en.Err = e.buf, nil
	return e.en
}

// commit writes en's JSON as the named event, and flushes a writer with a
// Flush() error method.
func (e *StreamEncoder) commit(name string, en *enc) error {
	if en.Err != nil {
		return en.Err
	}
	// sse.Event copies its data before it returns, so the JSON buffer is
	// free: keep it, with its grown capacity, for the next event.
	e.buf = en.B[:0]
	if err := e.sse.Event(name, en.B); err != nil {
		return err
	}
	if e.flushErr != nil {
		return e.flushErr.Flush()
	}
	return nil
}

func (e *StreamEncoder) write(err error) error {
	if err != nil {
		return err
	}
	if e.flushErr != nil {
		return e.flushErr.Flush()
	}
	return nil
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
