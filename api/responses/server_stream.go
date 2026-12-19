package responses

import (
	"bytes"
	"cmp"
	"encoding/json/jsontext"
	"errors"
	"io"
	"time"
	"unicode/utf8"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonr"
	"charm.land/fantasy/v2/internal/jsonw"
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
// back verbatim. Annotations of a text part go out as output_text.annotation.added
// before its item ends. The final response holds the whole output and the
// usage. A finish of max tokens is response.incomplete with
// incomplete_details.reason max_output_tokens, a content filter the same
// with content_filter; a tool call marked Invalid was cut off, so it is
// emitted with status incomplete and its partial arguments, and the
// response stops on max_output_tokens, which is how the API reports a call
// it cut and how the client reads one back as Invalid.
//
// A rune split across two deltas of one part is held until the rest
// arrives, so it is not replaced on the wire. EventKeepalive is written as
// an SSE comment. Fail writes response.failed and ends the stream; after
// it Start, Event, Finish and Fail return an error without writing.
type StreamEncoder struct {
	opts      StreamOptions
	sse       *sse.Writer
	id        string
	model     string
	createdAt int64
	usage     fantasy.Usage
	started   bool
	seq       int
	// items maps a fantasy part index to its output item; output indexes
	// are dense in the order parts start.
	items map[int]*serverItem
	next  int
	// output holds the JSON of the finished items, for the final response.
	output []byte
	// truncated marks a tool call cut off by max tokens.
	truncated bool
	// pending holds the bytes of an incomplete UTF-8 sequence between
	// deltas of one part.
	pendingKind byte
	pendingPart int
	pending     []byte
	failed      bool
	buf         []byte // reused for each event's JSON
	ibuf        []byte // reused for each item's JSON
	flusher     interface{ Flush() }
	flushErr    interface{ Flush() error }
}

// serverItem is the encoder's state for one fantasy part.
type serverItem struct {
	kind    fantasy.PartKind
	index   int
	open    bool
	sent    int  // text, summary or argument bytes streamed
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
}

const (
	pendingText byte = iota + 1
	pendingReasoning
	pendingArguments
)

var errStreamFailed = errors.New("responses: stream already failed")

// NewStreamEncoder returns a server-side SSE encoder over w. A nil ID is
// taken from Start's info, or generated.
func NewStreamEncoder(w io.Writer, opts StreamOptions) *StreamEncoder {
	e := &StreamEncoder{opts: opts, id: opts.ID, model: opts.Model, sse: sse.NewWriter(w), items: make(map[int]*serverItem), buf: make([]byte, 0, 256), createdAt: time.Now().Unix()}
	e.flusher, _ = w.(interface{ Flush() })
	e.flushErr, _ = w.(interface{ Flush() error })
	if e.id == "" {
		e.id = newServerID("resp_", "")
	}
	return e
}

// Start records the response's id and model and writes response.created
// and response.in_progress.
func (e *StreamEncoder) Start(info fantasy.ResponseInfo) error {
	if e.failed {
		return errStreamFailed
	}
	if e.opts.ID == "" && info.ID != "" {
		e.id = info.ID
	}
	if e.opts.Model == "" && info.Model != "" {
		e.model = info.Model
	}
	return e.start()
}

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
	if e.failed {
		return errStreamFailed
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
		return e.sse.Comment("keepalive")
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
	it := &serverItem{kind: p.Kind, index: e.next}
	e.next++
	switch p.Kind {
	case fantasy.PartReasoning:
		if p.Reasoning != nil {
			it.id, it.enc = p.Reasoning.ID, string(p.Reasoning.Encrypted)
		}
	case fantasy.PartToolCall:
		if p.ToolCall == nil {
			return invalid("events", "tool call part has no tool call")
		}
		it.id, it.callID, it.name = p.ToolCall.ItemID, p.ToolCall.ID, p.ToolCall.Name
	case fantasy.PartText:
		if len(p.Annotations) > 0 {
			it.annots = p.Annotations
		}
	case fantasy.PartProvider:
		if p.Provider == nil || !p.Provider.From(API, "") || p.Provider.Data.Kind() != '{' || !p.Provider.Data.IsValid() {
			return invalid("events", "provider part without an item of this API")
		}
		it.typ, it.raw = p.Provider.Type, p.Provider.Data
	default:
		return invalid("events", "part kind "+p.Kind.String()+" has no output item")
	}
	e.items[ev.Index] = it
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
	switch p.Kind {
	case fantasy.PartText:
		it.text = p.Text
		for _, a := range p.Annotations {
			if a.From(API, "") && len(a.Raw) > 0 {
				it.annots = append(it.annots, a)
			}
		}
		if err := e.flushFrom(ev.Index, pendingText, p.Text); err != nil {
			return err
		}
	case fantasy.PartReasoning:
		if p.Reasoning == nil {
			return invalid("events", "reasoning part has no reasoning")
		}
		it.id, it.enc, it.text = cmp.Or(p.Reasoning.ID, it.id), string(p.Reasoning.Encrypted), p.Reasoning.Text
		if err := e.flushFrom(ev.Index, pendingReasoning, p.Reasoning.Text); err != nil {
			return err
		}
	case fantasy.PartToolCall:
		c := p.ToolCall
		if c == nil {
			return invalid("events", "tool call part has no tool call")
		}
		it.id, it.callID, it.name = cmp.Or(c.ItemID, it.id), c.ID, c.Name
		it.text, it.invalid = validUTF8(arguments(c)), c.Invalid
		if c.Invalid {
			e.truncated = true
		}
		if err := e.flushFrom(ev.Index, pendingArguments, it.text); err != nil {
			return err
		}
	case fantasy.PartProvider:
		it.raw = p.Provider.Data
	}
	return e.itemDone(ev.Index)
}

// delta streams s as a delta of part. The tail of an incomplete rune is
// held for the next delta of the same part.
func (e *StreamEncoder) delta(part int, kind byte, s string) error {
	it := e.items[part]
	if it == nil {
		return invalid("events", "delta before its part start")
	}
	if s == "" {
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
	return e.emitDelta(part, kind, head)
}

// flushFrom streams what of full has not been streamed yet. The complete
// text supplies the rest of a carried rune, so the partial bytes are
// dropped instead of being sent as a replacement and then again.
func (e *StreamEncoder) flushFrom(part int, kind byte, full string) error {
	it := e.items[part]
	if e.pendingKind != 0 && e.pendingKind == kind && e.pendingPart == part && len(full) > it.sent {
		e.pendingKind, e.pending = 0, e.pending[:0]
	} else if err := e.flushPending(); err != nil {
		return err
	}
	return e.emitDelta(part, kind, full[clampSent(it.sent, len(full)):])
}

func (e *StreamEncoder) flushPending() error {
	if e.pendingKind == 0 {
		return nil
	}
	kind, part, s := e.pendingKind, e.pendingPart, string(e.pending)
	e.pendingKind, e.pending = 0, e.pending[:0]
	return e.emitDelta(part, kind, s)
}

// emitDelta writes one delta, with the item and part it belongs to.
func (e *StreamEncoder) emitDelta(part int, kind byte, s string) error {
	if s == "" {
		return nil
	}
	it := e.items[part]
	if err := e.openItem(part); err != nil {
		return err
	}
	index, typ := "content_index", EventTextDelta
	switch kind {
	case pendingReasoning:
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
	case pendingArguments:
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

// openItem writes output_item.added for a part, once.
func (e *StreamEncoder) openItem(part int) error {
	if err := e.start(); err != nil {
		return err
	}
	it := e.items[part]
	if it.open {
		return nil
	}
	it.open = true
	if it.kind == fantasy.PartText && it.id == "" {
		it.id = newServerID("msg_", "") // the API gives every message item an id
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
		for _, a := range it.annots {
			if err := e.indexed(it, EventAnnotationAdded, "content_index", func(en *enc, o *jsonw.Obj) {
				o.Int("annotation_index", 0)
				o.Raw("annotation", a.Raw)
			}); err != nil {
				return err
			}
		}
	}
	if it.part {
		switch it.kind {
		case fantasy.PartText:
			if err := e.partDone(it, EventTextDone, EventContentPartDone, func(en *enc) { en.contentPart(it) }); err != nil {
				return err
			}
		case fantasy.PartReasoning:
			if err := e.partDone(it, EventSummaryTextDone, EventSummaryPartDone, func(en *enc) { en.summaryPart(it.text) }); err != nil {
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
// or reasoning part.
func (e *StreamEncoder) partDone(it *serverItem, textDone, partDone string, f func(en *enc)) error {
	if err := e.indexed(it, textDone, "content_index", func(en *enc, o *jsonw.Obj) { o.StrAlways("text", it.text) }); err != nil {
		return err
	}
	return e.indexed(it, partDone, "content_index", func(en *enc, o *jsonw.Obj) {
		if o.Name("part") {
			f(en)
		}
	})
}

// Finish writes response.completed, or response.incomplete when the reply
// was cut off. A tool call cut off forces max_output_tokens, whatever the
// finish says.
func (e *StreamEncoder) Finish(ev fantasy.Event) error {
	if e.failed {
		return errStreamFailed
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
// ends the stream: later calls return errStreamFailed without writing.
func (e *StreamEncoder) Fail(err error) error {
	if e.failed {
		return errStreamFailed
	}
	if err := e.start(); err != nil {
		return err
	}
	e.failed = true
	e.pendingKind, e.pending = 0, e.pending[:0]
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
func (e *StreamEncoder) Flush() error {
	if e.flushErr != nil {
		return e.flushErr.Flush()
	}
	if e.flusher != nil {
		e.flusher.Flush()
	}
	return nil
}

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
	if e.flushErr != nil {
		return e.flushErr.Flush()
	}
	return nil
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

// itemID writes a message item's generated id, a tool call's item id and
// a reasoning item's id, which is the one replay asks for.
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

// validUTF8 replaces each invalid byte with U+FFFD the way jsonw quotes a
// string, so sent counts the bytes a client decodes.
func validUTF8(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	var b []byte
	for len(s) > 0 {
		r, n := utf8.DecodeRuneInString(s)
		if r == utf8.RuneError && n == 1 {
			b = append(b, "\uFFFD"...)
		} else {
			b = append(b, s[:n]...)
		}
		s = s[n:]
	}
	return string(b)
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
