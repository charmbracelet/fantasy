package responses

import (
	"bytes"
	"cmp"
	"encoding/json/jsontext"
	"io"
	"time"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonr"
	"charm.land/fantasy/v2/internal/jsonw"
	"charm.land/fantasy/v2/internal/servercodec"
	"charm.land/fantasy/v2/sse"
)

// StreamOptions configures a server-side stream encoder.
type StreamOptions struct {
	// Usage writes a usage object in the final response even when no
	// usage event reported one, as zero counts: the API always reports
	// usage, and clients that read it without a check find it. Off, a
	// response with no usage reported carries none.
	Usage bool
	// ID is the response id. It overrides the id of Start's info and the
	// generated one.
	ID string
	// Model is the model the reply reports. It overrides the model of
	// Start's info.
	Model string
	// SkipForeignProvider skips a provider part another API made instead
	// of failing the stream on it. Off, such a part is refused with
	// ErrInvalidRequest when it starts; on, a gateway serving a
	// non-Responses upstream through /v1/responses can skip the foreign
	// items and finish the stream.
	SkipForeignProvider bool
}

// StreamEncoder turns fantasy events into Responses events, the shape a
// gateway answers a streaming request with:
//
//	response.created → response.in_progress → per item
//	response.output_item.added → response.content_part.added →
//	response.output_text.delta… → response.output_text.done →
//	response.content_part.done → response.output_item.done →
//	response.completed
//
// sequence_number counts every event from 0. A reasoning part is a
// reasoning item with one summary part (summary_text.delta), a tool call a
// function_call item (function_call_arguments.delta) identified by call_id,
// and a provider part (a built-in tool item) the item it came from, written
// back verbatim. Annotations of a text part go out as
// output_text.annotation.added before its item ends. Every item gets an id,
// the one the part carried or a generated msg_, rs_ or fc_ id, except
// reasoning another API made. The final response holds the whole output and
// the usage. A finish of max tokens is response.incomplete with
// incomplete_details.reason max_output_tokens, a content filter the same
// with content_filter; a tool call marked Invalid was cut off, so it is
// emitted with status incomplete and its partial arguments, and the
// response stops on max_output_tokens, which is how the API reports a call
// it cut and how the client reads one back as Invalid.
//
// A reasoning part's summary deltas stream as they arrive, since its
// producer may be known only at its end (a client starts a reasoning part
// before its Reasoning). At the end, reasoning another API made (not
// Reasoning.From with this API) is written text-only: its encrypted_content
// and id are another API's and are left out, so the item is not replayable
// here. A provider part from another API is refused when the part starts,
// or skipped without an output item when SkipForeignProvider is set.
//
// A rune split across two deltas of one part is held until the rest
// arrives, so it is not replaced on the wire; each part carries its own
// tail, so interleaved parts complete their own runes. EventKeepalive is
// written as an SSE comment once the stream has started; before Start
// (response.created) it is dropped, so a pre-output keepalive cannot commit
// the response ahead of a failover. A delta whose kind contradicts its
// part's kind, or an annotation whose raw JSON is not JSON, is refused with
// ErrInvalidRequest naming the event; an invalid annotation fails the
// stream, so Finish cannot complete a response without the item. Finish
// writes the terminal event and ends the stream: after it, as after Fail,
// Start, Event, Finish and Fail return an error without writing. Flush still
// flushes.
type StreamEncoder struct {
	opts      StreamOptions
	sse       *sse.Writer
	id        string
	model     string
	createdAt int64
	usage     fantasy.Usage
	started   bool
	// state is the stream's terminal state, once Finish or Fail ended it.
	state servercodec.State
	seq   int
	// items maps a fantasy part index to its output item; output indexes
	// are dense in the order parts start. order lists the part indexes in
	// part-start order, for flushing held runes at Finish.
	items map[int]*serverItem
	order []int
	next  int
	// output holds the JSON of the finished items, for the final response.
	output []byte
	// truncated marks a tool call cut off by max tokens.
	truncated bool
	buf       []byte // reused for each event's JSON
	ibuf      []byte // reused for each item's JSON
	// flush flushes the writer after every event, when it can report an
	// error; sse.Writer flushes a Flush()-style one itself.
	flush servercodec.Flusher
}

// serverItem is the encoder's state for one fantasy part.
type serverItem struct {
	kind    fantasy.PartKind
	index   int
	open    bool
	sent    int  // text, summary or argument bytes streamed, as the client decodes them
	part    bool // content part or summary part added was written
	id      string
	callID  string
	name    string
	text    string // final text, summary text or arguments
	enc     string
	invalid bool
	annots  []fantasy.Annotation
	typ     string         // a provider item's type
	raw     jsontext.Value // a provider item, as it was
	// foreign marks a reasoning part another API made: written text-only,
	// without encrypted_content or id.
	foreign bool
	// skip marks a provider part another API made, skipped when
	// SkipForeignProvider is set: no item is written for it.
	skip bool
	// carry holds the leading bytes of a rune cut at the end of the part's
	// last delta, for its next delta to complete. Each part carries its own,
	// so interleaved parts never mix runes.
	carry servercodec.Carry
}

const (
	pendingText byte = iota + 1
	pendingReasoning
	pendingArguments
)

// NewStreamEncoder returns a server-side SSE encoder over w. A nil ID is
// taken from Start's info, or generated.
func NewStreamEncoder(w io.Writer, opts StreamOptions) *StreamEncoder {
	e := &StreamEncoder{opts: opts, id: opts.ID, model: opts.Model, sse: sse.NewWriter(w), items: make(map[int]*serverItem), buf: make([]byte, 0, 256), createdAt: time.Now().Unix(), flush: servercodec.NewFlusher(w)}
	e.id = servercodec.NewID("resp_", e.id, false)
	return e
}

// Start records the response's id and model and writes response.created
// and response.in_progress. Only the first Start counts: response.created
// has already announced the id and model.
func (e *StreamEncoder) Start(info fantasy.ResponseInfo) error {
	if err := e.ended(); err != nil {
		return err
	}
	if !e.started {
		if e.opts.ID == "" && info.ID != "" {
			e.id = info.ID
		}
		if e.opts.Model == "" && info.Model != "" {
			e.model = info.Model
		}
	}
	return e.start()
}

// ended reports a stream that already ended, by an error or the terminal
// event.
func (e *StreamEncoder) ended() error { return e.state.Err(API) }

// start writes response.created and response.in_progress, once.
func (e *StreamEncoder) start() error {
	if e.started {
		return nil
	}
	r := serverReply{id: e.id, model: e.model, created: e.createdAt, status: "in_progress"}
	for _, typ := range [...]string{EventCreated, EventInProgress} {
		if err := e.emit(typ, func(en *enc, o *jsonw.Obj) {
			if o.Name("response") {
				en.reply(&r)
			}
		}); err != nil {
			return err
		}
	}
	e.started = true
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
	case fantasy.EventPartStart:
		return e.partStart(ev)
	case fantasy.EventPartEnd:
		return e.partEnd(ev)
	case fantasy.EventTextDelta:
		return e.delta(ev.Index, pendingText, ev.Delta)
	case fantasy.EventReasoningDelta:
		return e.delta(ev.Index, pendingReasoning, ev.Delta)
	case fantasy.EventToolInputDelta:
		return e.delta(ev.Index, pendingArguments, ev.Delta)
	case fantasy.EventUsage:
		if ev.Usage != nil {
			e.usage = e.usage.Merge(*ev.Usage)
		}
	case fantasy.EventKeepalive:
		if !e.started {
			return nil
		}
		if err := e.sse.Comment("keepalive"); err != nil {
			return err
		}
		return e.flush.AfterEvent()
	case fantasy.EventFinish:
		return e.Finish(ev)
	}
	return nil
}

// partStart records the part and the identity of a reasoning part or a
// tool call; nothing is written until the part says something.
func (e *StreamEncoder) partStart(ev fantasy.Event) error {
	p := ev.Part
	if p == nil {
		return invalid("events", "part start event has no part")
	}
	if _, ok := e.items[ev.Index]; ok {
		return invalid("events", "part started twice")
	}
	if p.Kind == fantasy.PartProvider && e.opts.SkipForeignProvider && p.Provider != nil && !p.Provider.From(API, "") {
		// Another API's provider item has no shape here: skip the part
		// without consuming an output index, and write nothing for it.
		e.items[ev.Index] = &serverItem{kind: p.Kind, skip: true}
		e.order = append(e.order, ev.Index)
		return nil
	}
	it := &serverItem{kind: p.Kind, index: e.next}
	e.next++
	switch p.Kind {
	case fantasy.PartReasoning:
		// The producer may be known only at the part's end; another API's
		// reasoning never writes its encrypted content or id.
		if p.Reasoning != nil {
			if p.Reasoning.From(API, "") {
				it.id, it.enc = servercodec.NewID("rs_", p.Reasoning.ID, false), string(p.Reasoning.Encrypted)
			} else {
				it.foreign = true
			}
		}
	case fantasy.PartToolCall:
		if p.ToolCall == nil {
			return invalid("events", "tool call part has no tool call")
		}
		it.id, it.callID, it.name = p.ToolCall.ItemID, p.ToolCall.ID, p.ToolCall.Name
	case fantasy.PartText:
		it.annots = wireAnnotations(p.Annotations)
	case fantasy.PartProvider:
		if p.Provider == nil || !p.Provider.From(API, "") || !servercodec.IsObject(p.Provider.Data) {
			return invalid("events", "provider part without an item of this API")
		}
		it.typ, it.raw = p.Provider.Type, p.Provider.Data
	default:
		return invalid("events", "part kind "+p.Kind.String()+" has no output item")
	}
	e.items[ev.Index] = it
	e.order = append(e.order, ev.Index)
	return nil
}

// partEnd writes what the part's end adds: the text, summary or arguments
// not yet streamed, the part's and item's done events.
func (e *StreamEncoder) partEnd(ev fantasy.Event) error {
	p := ev.Part
	it := e.items[ev.Index]
	if p == nil || it == nil {
		return invalid("events", "part end event has no part, or came before its part start")
	}
	if it.skip {
		return nil
	}
	switch p.Kind {
	case fantasy.PartText:
		it.text = p.Text
		// The end's annotations replace the start's: a part that carries
		// them at both ends writes each once.
		if len(p.Annotations) > 0 {
			it.annots = wireAnnotations(p.Annotations)
		}
		if err := e.flushFrom(ev.Index, p.Text); err != nil {
			return err
		}
	case fantasy.PartReasoning:
		r := p.Reasoning
		if r == nil {
			return invalid("events", "reasoning part has no reasoning")
		}
		// The producer is known only here (a part starts before its
		// Reasoning). Another API's reasoning is text-only: its encrypted
		// content and id are not this API's to replay.
		if r.From(API, "") {
			it.id, it.enc = servercodec.NewID("rs_", cmp.Or(r.ID, it.id), false), string(r.Encrypted)
		} else {
			it.foreign, it.id, it.enc = true, "", ""
		}
		it.text = r.Text
		if err := e.flushFrom(ev.Index, r.Text); err != nil {
			return err
		}
	case fantasy.PartToolCall:
		c := p.ToolCall
		if c == nil {
			return invalid("events", "tool call part has no tool call")
		}
		it.id, it.callID, it.name = cmp.Or(c.ItemID, it.id), c.ID, c.Name
		it.text, it.invalid = servercodec.ValidUTF8(arguments(c)), c.Invalid
		if c.Invalid {
			e.truncated = true
		}
		if err := e.flushFrom(ev.Index, it.text); err != nil {
			return err
		}
	case fantasy.PartProvider:
		if p.Provider == nil || !p.Provider.From(API, "") || !servercodec.IsObject(p.Provider.Data) {
			return invalid("events", "provider part without an item of this API")
		}
		it.raw = p.Provider.Data
	}
	return e.itemDone(ev.Index)
}

// wireAnnotations is the annotations of this API that have raw JSON, the
// only ones the wire carries.
func wireAnnotations(as []fantasy.Annotation) []fantasy.Annotation {
	var out []fantasy.Annotation
	for _, a := range as {
		if a.From(API, "") && len(a.Raw) > 0 {
			out = append(out, a)
		}
	}
	return out
}

// delta streams s as a delta of part. A rune cut at the end of s is held on
// the part's own carry for its next delta to complete, so interleaved parts
// never mix their runes. A delta kind that does not match the part's kind is
// refused.
func (e *StreamEncoder) delta(part int, kind byte, s string) error {
	it := e.items[part]
	if it == nil {
		return invalid("events", "delta before its part start")
	}
	if it.skip {
		return nil
	}
	if kind != deltaKind(it.kind) {
		return invalid("events", "delta kind does not match the "+it.kind.String()+" part")
	}
	if s == "" {
		return nil
	}
	return e.emitDelta(part, it.carry.Push(s))
}

// flushFrom streams what of full has not been streamed yet. The complete
// text supplies the rest of a carried rune, so the partial bytes are
// dropped instead of being sent as a replacement and then again; when it
// does not, the held bytes go out as they are.
func (e *StreamEncoder) flushFrom(part int, full string) error {
	it := e.items[part]
	full = servercodec.ValidUTF8(full) // sent counts these bytes
	if held := it.carry.Complete(full, it.sent); held != "" {
		if err := e.emitDelta(part, held); err != nil {
			return err
		}
	}
	return e.emitDelta(part, full[clampSent(it.sent, len(full)):])
}

// flushHeld writes part's held rune tail as it is: the boundary cannot
// complete it, and the delta it came from would have written it.
func (e *StreamEncoder) flushHeld(part int) error {
	it := e.items[part]
	if it == nil || it.skip {
		return nil
	}
	held := it.carry.Held()
	if held == "" {
		return nil
	}
	return e.emitDelta(part, held)
}

// deltaKind is the pending kind of a part's deltas.
func deltaKind(k fantasy.PartKind) byte {
	switch k {
	case fantasy.PartReasoning:
		return pendingReasoning
	case fantasy.PartToolCall:
		return pendingArguments
	case fantasy.PartText:
		return pendingText
	}
	return 0
}

// emitDelta writes one delta, with the item and part it belongs to. The
// event type and index come from the item's kind, never from the delta's.
func (e *StreamEncoder) emitDelta(part int, s string) error {
	if s == "" {
		return nil
	}
	// Written with invalid bytes replaced, and so counted that way: a count
	// of the raw bytes would resend part of the text at the part's end.
	s = servercodec.ValidUTF8(s)
	it := e.items[part]
	if err := e.openItem(part); err != nil {
		return err
	}
	index, typ := "content_index", EventTextDelta
	switch it.kind {
	case fantasy.PartReasoning:
		index, typ = "summary_index", EventSummaryTextDelta
		if !it.part {
			if err := e.indexed(it, EventSummaryPartAdded, index, func(en *enc, o *jsonw.Obj) {
				if o.Name("part") {
					en.summaryPart("")
				}
			}); err != nil {
				return err
			}
			it.part = true
		}
	case fantasy.PartToolCall:
		index, typ = "", EventArgumentsDelta
	default:
		if !it.part {
			if err := e.indexed(it, EventContentPartAdded, index, func(en *enc, o *jsonw.Obj) {
				if o.Name("part") {
					en.contentPart(it)
				}
			}); err != nil {
				return err
			}
			it.part = true
		}
	}
	err := e.emit(typ, func(en *enc, o *jsonw.Obj) {
		en.locate(o, it)
		if index != "" {
			o.Int(index, 0)
		}
		o.StrAlways("delta", s)
	})
	it.sent += len(s)
	return err
}

// openItem writes output_item.added for a part, once. A message item gets
// a msg_ id and a tool call an fc_ id when the part carried none, as the
// API gives every item one; a reasoning item's rs_ id is set where its
// producer is known, at its start or its end.
func (e *StreamEncoder) openItem(part int) error {
	if err := e.start(); err != nil {
		return err
	}
	it := e.items[part]
	if it.open {
		return nil
	}
	it.open = true
	if it.id == "" && !it.foreign {
		switch it.kind {
		case fantasy.PartText:
			it.id = servercodec.NewID("msg_", "", false)
		case fantasy.PartToolCall:
			it.id = servercodec.NewID("fc_", "", false)
		}
	}
	return e.emit(EventItemAdded, func(en *enc, o *jsonw.Obj) {
		en.locate(o, it)
		if o.Name("item") {
			en.itemAdded(it)
		}
	})
}

// indexed writes a per-part event located at it, with its content or
// summary index; f adds the rest.
func (e *StreamEncoder) indexed(it *serverItem, typ, index string, f func(en *enc, o *jsonw.Obj)) error {
	return e.emit(typ, func(en *enc, o *jsonw.Obj) {
		en.locate(o, it)
		o.Int(index, 0)
		f(en, o)
	})
}

// itemDone writes the part's *.done events and output_item.done, and
// keeps the item for the final response.
func (e *StreamEncoder) itemDone(part int) error {
	it := e.items[part]
	if err := e.openItem(part); err != nil {
		return err
	}
	if it.kind == fantasy.PartText {
		for i, a := range it.annots {
			if !jsontext.Value(a.Raw).IsValid() {
				// The item cannot be written; fail the stream rather than
				// leave the item open for Finish to complete without it.
				e.state = servercodec.Failed
				return invalid("events", "annotation for "+EventAnnotationAdded+" is not JSON")
			}
			if err := e.indexed(it, EventAnnotationAdded, "content_index", func(en *enc, o *jsonw.Obj) {
				o.Int("annotation_index", int64(i))
				o.Raw("annotation", a.Raw)
			}); err != nil {
				return err
			}
		}
	}
	if it.part {
		switch it.kind {
		case fantasy.PartText:
			if err := e.partDone(it, EventTextDone, EventContentPartDone, "content_index", func(en *enc) { en.contentPart(it) }); err != nil {
				return err
			}
		case fantasy.PartReasoning:
			if err := e.partDone(it, EventSummaryTextDone, EventSummaryPartDone, "summary_index", func(en *enc) { en.summaryPart(it.text) }); err != nil {
				return err
			}
		}
	}
	if it.kind == fantasy.PartToolCall {
		if err := e.emit(EventArgumentsDone, func(en *enc, o *jsonw.Obj) { en.locate(o, it); o.StrAlways("arguments", it.text) }); err != nil {
			return err
		}
	}
	status := "completed"
	if it.invalid {
		status = "incomplete"
	}
	en := enc{Enc: jsonw.Enc{B: e.ibuf[:0]}}
	en.outputItem(it, status)
	if en.Err != nil {
		e.ibuf = en.B[:0]
		return en.Err
	}
	e.ibuf = en.B
	e.output = appendItem(e.output, en.B)
	return e.emit(EventItemDone, func(en *enc, o *jsonw.Obj) {
		en.locate(o, it)
		o.Raw("item", e.ibuf)
	})
}

// partDone writes the text done event and the part done event of a text
// or reasoning part, both located by index, content_index or summary_index.
func (e *StreamEncoder) partDone(it *serverItem, textDone, partDone, index string, f func(en *enc)) error {
	if err := e.indexed(it, textDone, index, func(en *enc, o *jsonw.Obj) { o.StrAlways("text", it.text) }); err != nil {
		return err
	}
	return e.indexed(it, partDone, index, func(en *enc, o *jsonw.Obj) {
		if o.Name("part") {
			f(en)
		}
	})
}

// Finish writes response.completed, or response.incomplete when the reply
// was cut off. A tool call cut off forces max_output_tokens, whatever the
// finish says. The stream is finished from here: later calls fail without
// writing.
func (e *StreamEncoder) Finish(ev fantasy.Event) error {
	if err := e.ended(); err != nil {
		return err
	}
	for _, part := range e.order {
		if err := e.flushHeld(part); err != nil {
			return err
		}
	}
	if err := e.start(); err != nil {
		return err
	}
	if ev.Usage != nil {
		e.usage = e.usage.Merge(*ev.Usage)
	}
	typ, status, reason := EventCompleted, "completed", ""
	switch {
	case e.truncated || ev.Finish == fantasy.FinishLength:
		typ, status, reason = EventIncomplete, "incomplete", "max_output_tokens"
	case ev.Finish == fantasy.FinishContentFilter && finishRaw(ev) != "completed":
		typ, status, reason = EventIncomplete, "incomplete", "content_filter"
	}
	var u *Usage
	if e.opts.Usage || !e.usage.IsZero() {
		w := serverUsage(e.usage)
		u = &w
	}
	r := serverReply{id: e.id, model: e.model, created: e.createdAt, status: status, reason: reason, output: e.output, usage: u}
	e.state = servercodec.Finished // sticky from here: a write that fails is not retried
	return e.emit(typ, func(en *enc, o *jsonw.Obj) {
		if o.Name("response") {
			en.reply(&r)
		}
	})
}

// finishRaw is the status the model reported for a finish, when it is
// one of the API's.
func finishRaw(ev fantasy.Event) string {
	if ev.Info == nil {
		return ""
	}
	return ev.Info.FinishRaw
}

// Fail writes response.failed with the error and the output so far. It
// ends the stream: later calls return an error without writing.
func (e *StreamEncoder) Fail(err error) error {
	if err := e.ended(); err != nil {
		return err
	}
	if err := e.start(); err != nil {
		return err
	}
	e.state = servercodec.Failed
	body, _ := serverError(err)
	r := serverReply{id: e.id, model: e.model, created: e.createdAt, status: "failed", output: e.output, failure: &body}
	return e.emit(EventFailed, func(en *enc, o *jsonw.Obj) {
		if o.Name("response") {
			en.reply(&r)
		}
	})
}

// Flush flushes the underlying writer when it supports either Flush() or
// Flush() error.
func (e *StreamEncoder) Flush() error { return e.flush.Flush() }

// emit writes one event, named by its type, with its sequence number; f
// adds the other members. The buffer is reused for every event.
func (e *StreamEncoder) emit(typ string, f func(en *enc, o *jsonw.Obj)) error {
	en := enc{Enc: jsonw.Enc{B: e.buf[:0]}}
	o := en.Object(nil)
	o.StrAlways("type", typ)
	o.Int("sequence_number", int64(e.seq))
	f(&en, &o)
	o.End()
	if en.Err != nil {
		e.buf = en.B[:0]
		return en.Err
	}
	err := e.sse.Event(typ, en.B)
	e.buf = en.B[:0]
	if err != nil {
		return err
	}
	e.seq++
	return e.flush.AfterEvent()
}

// locate writes the item and output index members of a per-item event.
func (e *enc) locate(o *jsonw.Obj, it *serverItem) {
	if it.id != "" && it.kind != fantasy.PartProvider {
		o.StrAlways("item_id", it.id)
	}
	o.Int("output_index", int64(it.index))
}

// contentPart writes an output_text content part.
func (e *enc) contentPart(it *serverItem) {
	p := e.Object(nil)
	p.StrAlways("type", PartOutputText)
	p.StrAlways("text", it.text)
	if p.Name("annotations") {
		e.List(len(it.annots), func(i int) { e.Raw(it.annots[i].Raw) })
	}
	p.End()
}

// summaryPart writes a summary_text part.
func (e *enc) summaryPart(text string) {
	p := e.Object(nil)
	p.StrAlways("type", PartSummaryText)
	p.StrAlways("text", text)
	p.End()
}

var itemTypes = [...]string{
	fantasy.PartText:      ItemMessage,
	fantasy.PartReasoning: ItemReasoning,
	fantasy.PartToolCall:  ItemFunctionCall,
}

// itemAdded writes the output_item.added item of a part.
func (e *enc) itemAdded(it *serverItem) {
	if it.kind == fantasy.PartProvider {
		o := e.Object(nil)
		o.StrAlways("type", it.typ)
		o.Str("id", rawID(it.raw))
		o.StrAlways("status", "in_progress")
		o.End()
		return
	}
	o := e.Object(nil)
	o.StrAlways("type", itemTypes[it.kind])
	e.itemID(&o, it)
	o.StrAlways("status", "in_progress")
	switch it.kind {
	case fantasy.PartText:
		o.StrAlways("role", "assistant")
		if o.Name("content") {
			e.B = append(e.B, '[', ']')
		}
	case fantasy.PartReasoning:
		if o.Name("summary") {
			e.B = append(e.B, '[', ']')
		}
		o.Str("encrypted_content", it.enc)
	case fantasy.PartToolCall:
		o.StrAlways("call_id", it.callID)
		o.StrAlways("name", it.name)
		o.StrAlways("arguments", "")
	}
	o.End()
}

// outputItem writes a finished output item, or a provider part's item as
// it came; status is completed, or incomplete for a tool call the model
// was cut off in.
func (e *enc) outputItem(it *serverItem, status string) {
	if it.kind == fantasy.PartProvider {
		e.Raw(it.raw)
		return
	}
	o := e.Object(nil)
	o.StrAlways("type", itemTypes[it.kind])
	e.itemID(&o, it)
	o.StrAlways("status", status)
	switch it.kind {
	case fantasy.PartText:
		o.StrAlways("role", "assistant")
		if o.Name("content") {
			e.List(1, func(int) { e.contentPart(it) })
		}
	case fantasy.PartReasoning:
		if o.Name("summary") {
			e.List(boolInt(it.text != ""), func(int) { e.summaryPart(it.text) })
		}
		o.Str("encrypted_content", it.enc)
	case fantasy.PartToolCall:
		o.StrAlways("call_id", it.callID)
		o.StrAlways("name", it.name)
		o.StrAlways("arguments", it.text)
	}
	o.End()
}

// itemID writes an item's id, the one the part carried or the one generated
// when it opened. Every output item gets one, as the API's do.
func (e *enc) itemID(o *jsonw.Obj, it *serverItem) {
	if it.id != "" {
		o.StrAlways("id", it.id)
	}
}

// rawID is the id member of a provider item, "" when it has none.
func rawID(raw jsontext.Value) string {
	var s []byte
	id := ""
	d := jsontext.NewDecoder(bytes.NewReader(raw), jsontext.AllowDuplicateNames(true))
	_ = jsonr.Object(d, &s, API, func(name []byte) error {
		if string(name) == "id" {
			id, _ = jsonr.String(d, &s, API)
			return nil
		}
		return d.SkipValue()
	})
	return id
}

// clampSent keeps a remainder inside full when a part's final text is
// shorter than what was streamed.
func clampSent(sent, n int) int {
	if sent < n {
		return sent
	}
	return n
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
