package messages

import (
	"cmp"
	"encoding/json/jsontext"
	"net/http"
	"slices"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonr"
	"charm.land/fantasy/v2/internal/jsonw"
	"charm.land/fantasy/v2/internal/wire"
	"charm.land/fantasy/v2/sse"
	"charm.land/fantasy/v2/transport"
)

// block is the client's state for one wire content block.
type block struct {
	part int // index in the final message; -1 for blocks not surfaced
	kind fantasy.PartKind
	open bool
	id   string
	name string
	text []byte // text, thinking or tool input JSON
	sig  []byte
	// data is redacted thinking, or a compaction block's encrypted_content.
	data string
	// cites are a text block's citations as they arrive, in order: those
	// of content_block_start, then one per citations_delta.
	cites []jsontext.Value
	raw   []byte // provider blocks: the block as content_block_start sent it
	input []byte // the whole input of a tool call that content_block_start sent
	typ   string
}

// blockCompaction is the opaque block whose deltas are its content, as
// text, rather than the JSON of its input.
const blockCompaction = "compaction"

// stream turns wire events into fantasy events. It is shared by the SSE
// path and the non-streaming path, which replays a Response through it.
type stream struct {
	// fin is the Info of EventFinish, a field so finishing does not
	// allocate.
	fin    fantasy.ResponseInfo
	model  string // requested model, used when the response names none
	header http.Header
	resp   *http.Response

	started  bool
	producer string
	capture  bool                      // Request.CaptureExtra; off costs nothing
	extra    map[string]jsontext.Value // bounded response-level members so far
	blocks   []block
	nparts   int
	stop     string
	usage    Usage // latest reported value of each counter
	done     bool
	err      error
}

// finishReason maps a stop_reason. pause_turn (a server tool loop paused
// mid-turn) is FinishUnknown: the turn is incomplete but nothing failed.
func finishReason(stop string) fantasy.FinishReason {
	switch stop {
	case "end_turn", "stop_sequence":
		return fantasy.FinishStop
	case "max_tokens", "model_context_window_exceeded":
		return fantasy.FinishLength
	case "tool_use":
		return fantasy.FinishToolCalls
	case "refusal", "content_filtered", "guardrail_intervened":
		return fantasy.FinishContentFilter
	}
	return fantasy.FinishUnknown
}

// start emits EventStart once. Producer uses the requested model so replay
// matches aliases; the served model goes in Info.Model.
func (s *stream) start(yield func(fantasy.Event, error) bool, id, model string) bool {
	if s.started {
		return true
	}
	s.started = true
	if model == "" {
		model = s.model
	}
	s.producer = fantasy.ProducerOf(API, cmp.Or(s.model, model))
	var extra map[string]jsontext.Value
	if s.capture {
		extra = jsonr.CloneInfo(s.extra)
	}
	return yield(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: id, Model: model, Header: s.header, Extra: extra}}, nil)
}

// noteMessage merges a message's bounded unmodeled members, and those of
// its usage, into the stream's response-level Extra. Top-level members
// win over usage members of the same name. Only with CaptureExtra.
func (s *stream) noteMessage(m *Response) {
	if !s.capture {
		return
	}
	jsonr.MergeInfo(&s.extra, m.Usage.infoExtra, true)
	jsonr.MergeInfo(&s.extra, m.Usage.Extra, true)
	jsonr.MergeInfo(&s.extra, m.infoExtra, true)
	jsonr.MergeInfo(&s.extra, m.Extra, true)
}

// usageEvent reports the counters in u that are set, folding the cache
// counters into InputTokens as fantasy expects. message_start's
// output_tokens is a placeholder, so output is taken only when asked.
func (s *stream) usageEvent(yield func(fantasy.Event, error) bool, u *Usage, output bool) bool {
	var out fantasy.Usage
	if u.InputTokens+u.CacheCreationInputTokens+u.CacheReadInputTokens > 0 {
		if u.InputTokens != 0 {
			s.usage.InputTokens = u.InputTokens
		}
		if u.CacheCreationInputTokens != 0 {
			s.usage.CacheCreationInputTokens = u.CacheCreationInputTokens
		}
		if u.CacheReadInputTokens != 0 {
			s.usage.CacheReadInputTokens = u.CacheReadInputTokens
		}
		out.InputTokens = s.usage.InputTokens + s.usage.CacheCreationInputTokens + s.usage.CacheReadInputTokens
		out.CacheReadTokens = s.usage.CacheReadInputTokens
		out.CacheWriteTokens = s.usage.CacheCreationInputTokens
	}
	if output {
		out.OutputTokens = u.OutputTokens
	}
	if out == (fantasy.Usage{}) {
		return true
	}
	return yield(fantasy.Event{Kind: fantasy.EventUsage, Usage: &out}, nil)
}

// handle processes one event and reports whether to keep going.
func (s *stream) handle(e *StreamEvent, yield func(fantasy.Event, error) bool) bool {
	switch e.Type {
	case EventMessageStart:
		m := &e.Message
		s.noteMessage(m)
		return s.start(yield, m.ID, m.Model) && s.usageEvent(yield, &m.Usage, false)
	case EventContentBlockStart:
		return s.start(yield, "", "") && s.blockStart(e, yield)
	case EventContentBlockDelta:
		return s.blockDelta(e, yield)
	case EventContentBlockStop:
		if e.Index < 0 || e.Index >= len(s.blocks) {
			return true
		}
		return s.blockStop(e.Index, yield, true)
	case EventMessageDelta:
		if e.Delta.StopReason != "" {
			s.stop = e.Delta.StopReason
		}
		// Input counters here are cumulative (server tools add passes), so
		// they replace message_start's rather than being ignored.
		if s.capture {
			jsonr.MergeInfo(&s.extra, e.Usage.infoExtra, true)
			jsonr.MergeInfo(&s.extra, e.Usage.Extra, true)
			jsonr.MergeInfo(&s.extra, e.Delta.infoExtra, true)
		}
		return s.start(yield, "", "") && s.usageEvent(yield, &e.Usage, true)
	case EventMessageStop:
		if !s.start(yield, "", "") {
			return false
		}
		// A block still open here never got its content_block_stop: the
		// API cut it off (max_tokens inside a tool call sends no stop).
		for i := range s.blocks {
			if s.blocks[i].open && !s.blockStop(i, yield, false) {
				return false
			}
		}
		s.done = true
		yield(fantasy.Event{Kind: fantasy.EventFinish, Finish: finishReason(s.stop), Info: s.finishInfo(s.stop)}, nil)
		return false
	case EventError, "":
		if e.Type == "" && !e.failed {
			return true
		}
		s.err = streamError(&e.Error)
		return false
	case EventPing:
		return yield(fantasy.Event{Kind: fantasy.EventKeepalive}, nil)
	}
	return true // future event types
}

func (s *stream) blockStart(e *StreamEvent, yield func(fantasy.Event, error) bool) bool {
	if e.Index < 0 || e.Index > 1<<16 {
		s.err = &fantasy.Error{Kind: fantasy.ErrUnknown, API: API, Message: "content block index out of range"}
		return false
	}
	if e.Index >= len(s.blocks) {
		s.blocks = slices.Grow(s.blocks, e.Index+1-len(s.blocks))[:e.Index+1]
	}
	b := &s.blocks[e.Index]
	if b.open {
		s.err = &fantasy.Error{Kind: fantasy.ErrUnknown, API: API, Message: "content block started twice"}
		return false
	}
	cb := &e.ContentBlock
	*b = block{part: -1, open: true}
	p := &fantasy.Part{}
	switch cb.Type {
	case BlockText:
		p.Kind = fantasy.PartText
		e.Delta = Delta{Type: DeltaText, Text: cb.Text}
		b.cites = citations(cb.Extra["citations"])
	case BlockThinking:
		p.Kind = fantasy.PartReasoning
		e.Delta = Delta{Type: DeltaThinking, Thinking: cb.Thinking}
		b.sig = append(b.sig, cb.Signature...)
	case BlockRedactedThinking:
		p.Kind = fantasy.PartReasoning
		b.data = cb.Data
	case BlockToolUse:
		p.Kind = fantasy.PartToolCall
		b.id, b.name = cb.ID, cb.Name
		p.ToolCall = &fantasy.ToolCall{ID: cb.ID, Name: cb.Name}
		if in := cb.Input; in.Kind() == '{' && !wire.Blank(in[1:len(in)-1]) {
			b.input = in
		}
	default:
		if len(cb.Raw) == 0 {
			return true // request-only types (image, tool_result) never arrive here
		}
		// Opaque blocks become provider parts, replayed verbatim; any
		// input_json_delta (server_tool_use) or compaction_delta is patched
		// in at the stop.
		p.Kind = fantasy.PartProvider
		b.raw, b.typ = cb.Raw, cb.Type
		p.Provider = &fantasy.ProviderBlock{Producer: s.producer, Type: cb.Type}
	}
	b.kind = p.Kind
	b.part = s.nparts
	s.nparts++
	// Content the start already carries is a delta like the rest, or the
	// part would end with text no delta reported.
	return yield(fantasy.Event{Kind: fantasy.EventPartStart, Index: b.part, Part: p}, nil) && s.blockDelta(e, yield)
}

func (s *stream) blockDelta(e *StreamEvent, yield func(fantasy.Event, error) bool) bool {
	if e.Index < 0 || e.Index >= len(s.blocks) {
		return true
	}
	b := &s.blocks[e.Index]
	if !b.open || b.part < 0 {
		return true
	}
	d := &e.Delta
	ev := fantasy.Event{Index: b.part}
	switch {
	case d.Type == DeltaText && b.kind == fantasy.PartText:
		ev.Kind, ev.Delta = fantasy.EventTextDelta, d.Text
	case d.Type == DeltaThinking && b.kind == fantasy.PartReasoning:
		ev.Kind, ev.Delta = fantasy.EventReasoningDelta, d.Thinking
	case d.Type == DeltaInputJSON && b.kind == fantasy.PartToolCall:
		ev.Kind, ev.Delta = fantasy.EventToolInputDelta, d.PartialJSON
	case d.Type == DeltaSignature && b.kind == fantasy.PartReasoning:
		b.sig = append(b.sig, d.Signature...)
		return true
	case d.Type == DeltaCitations && b.kind == fantasy.PartText:
		// Reported with the part at its end, once all its text is known.
		// A null citation adds nothing.
		if k := d.Citation.Kind(); k != 0 && k != 'n' {
			b.cites = append(b.cites, d.Citation)
		}
		return true
	case b.kind == fantasy.PartProvider && (d.Type == DeltaInputJSON || d.Type == DeltaCompaction):
		b.text = jsonr.AppendGrow(b.text, d.PartialJSON+d.Content) // a delta has one
		b.data = cmp.Or(d.EncryptedContent, b.data)
		return true
	default:
		return true
	}
	if ev.Delta == "" {
		return true
	}
	b.text = jsonr.AppendGrow(b.text, ev.Delta)
	return yield(ev, nil)
}

// blockStop closes block i. complete is false when message_stop closed it
// rather than its own content_block_stop.
func (s *stream) blockStop(i int, yield func(fantasy.Event, error) bool, complete bool) bool {
	b := &s.blocks[i]
	if !b.open {
		return true
	}
	b.open = false
	if b.part < 0 {
		return true
	}
	p := &fantasy.Part{Kind: b.kind}
	switch b.kind {
	case fantasy.PartText:
		p.Text = string(b.text)
		p.Annotations = annotations(b.cites, s.producer)
	case fantasy.PartReasoning:
		r := &fantasy.Reasoning{Text: string(b.text), Producer: s.producer}
		if len(b.sig) > 0 {
			r.Signature = b.sig
		}
		if b.data != "" {
			r.Encrypted = []byte(b.data)
		}
		p.Reasoning = r
	case fantasy.PartToolCall:
		if len(b.text) == 0 && len(b.input) > 0 {
			// Some compatible servers send the input whole at the start. It
			// counts only when no input_json_delta came, which would repeat it.
			b.text = b.input
			if !yield(fantasy.Event{Kind: fantasy.EventToolInputDelta, Index: b.part, Delta: string(b.input)}, nil) {
				return false
			}
		}
		p.ToolCall = &fantasy.ToolCall{ID: b.id, Name: b.name}
		wire.FinishToolCall(p.ToolCall, b.text, !complete)
	case fantasy.PartProvider:
		data, name := jsontext.Value(b.raw), "input"
		if b.typ == blockCompaction {
			name = "content"
			if len(b.text) > 0 {
				b.text = jsonw.AppendQuote(nil, string(b.text))
			}
			// The server reads the summary back from this, content or not.
			if b.data != "" {
				data = patch(data, "encrypted_content", jsonw.AppendQuote(nil, b.data))
			}
		}
		data = patch(data, name, b.text)
		p.Provider = &fantasy.ProviderBlock{Producer: s.producer, Type: b.typ, Data: data}
	}
	b.text, b.sig, b.raw, b.cites = nil, nil, nil, nil // ownership moved to the part
	return yield(fantasy.Event{Kind: fantasy.EventPartEnd, Index: b.part, Part: p}, nil)
}

// patch sets member name of the block obj to val, what its deltas added,
// leaving obj as it is when val is not a whole JSON value.
func patch(obj jsontext.Value, name string, val jsontext.Value) jsontext.Value {
	if len(val) > 0 && val.IsValid() {
		if d, err := setMember(obj, name, val); err == nil {
			return d
		}
	}
	return obj
}

// run decodes src to the end, then reports any error that stopped it.
func (s *stream) run(src sse.Source, yield func(fantasy.Event, error) bool) {
	var (
		dec eventDecoder
		ev  StreamEvent
	)
	dec.Capture = s.capture
	ka, _ := src.(sse.Commenter)
	for src.Next() {
		if ka != nil && ka.Comment() {
			if !yield(fantasy.Event{Kind: fantasy.EventKeepalive}, nil) {
				return
			}
			continue
		}
		if wire.Blank(src.Data()) {
			continue // an empty data line, sent as a keepalive
		}
		err := dec.decode(src.Data(), &ev)
		if string(src.Event()) == EventError && (err != nil || !ev.failed) {
			// Not Anthropic's envelope: a gateway's bare error, or text.
			ev.Type, ev.Error, err = EventError, parseDetail(src.Data()), nil
		}
		if err != nil {
			s.err = &fantasy.Error{Kind: fantasy.ErrUnknown, API: API, Message: "malformed stream event", Body: clone(src.Data()), Cause: err}
			break
		}
		if !s.handle(&ev, yield) {
			if s.err == nil {
				return // finished, or the consumer stopped
			}
			if fe, ok := s.err.(*fantasy.Error); ok && fe.Body == nil {
				fe.Body = clone(src.Data())
			}
			break
		}
	}
	if s.err == nil {
		if err := src.Err(); err != nil {
			s.err = transport.NetError(API, err)
		} else {
			s.err = &fantasy.Error{Kind: fantasy.ErrTransient, API: API, Message: "stream ended before message_stop"}
		}
	}
	yield(fantasy.Event{}, s.fail(s.err))
}

// fail completes an error that ends the stream with the response's
// headers and request id, as status errors carry them.
func (s *stream) fail(err error) error { return wire.AnnotateError(err, s.header) }

// replay feeds a non-streaming response through the stream machinery so
// both paths emit identical events.
func (s *stream) replay(r *Response, yield func(fantasy.Event, error) bool) {
	var ev StreamEvent
	emit := func(typ string, i int) bool {
		ev.Type, ev.Index = typ, i
		ok := s.handle(&ev, yield)
		if !ok && s.err != nil {
			yield(fantasy.Event{}, s.fail(s.err))
		}
		ev = StreamEvent{}
		return ok
	}
	ev.Message.ID, ev.Message.Model, ev.Message.Usage = r.ID, r.Model, r.Usage
	if s.capture {
		ev.Message.Extra, ev.Message.infoExtra = r.Extra, r.infoExtra
	}
	if !emit(EventMessageStart, 0) {
		return
	}
	for i := range r.Content {
		cb := &r.Content[i]
		// Extra carries a text block's citations, as a stream's
		// content_block_start does.
		ev.ContentBlock = ContentBlock{Type: cb.Type, ID: cb.ID, Name: cb.Name, Data: cb.Data, Signature: cb.Signature, Raw: cb.Raw, Extra: cb.Extra}
		if !emit(EventContentBlockStart, i) {
			return
		}
		switch cb.Type {
		case BlockText:
			ev.Delta.Type, ev.Delta.Text = DeltaText, cb.Text
		case BlockThinking:
			ev.Delta.Type, ev.Delta.Thinking = DeltaThinking, cb.Thinking
		case BlockToolUse:
			ev.Delta.Type, ev.Delta.PartialJSON = DeltaInputJSON, string(cb.Input)
		}
		if !emit(EventContentBlockDelta, i) {
			return
		}
		// A finished tool call ends the turn with stop_reason tool_use, so a
		// reply stopped by a token limit and ending in tool_use was cut inside it: leave the
		// block open for message_stop to close as incomplete, as the stream
		// does.
		if cb.Type == BlockToolUse && i == len(r.Content)-1 && finishReason(r.StopReason) == fantasy.FinishLength {
			continue
		}
		if !emit(EventContentBlockStop, i) {
			return
		}
	}
	ev.Delta.StopReason, ev.Usage.OutputTokens = r.StopReason, r.Usage.OutputTokens
	if emit(EventMessageDelta, 0) {
		emit(EventMessageStop, 0)
	}
}

func clone(b []byte) []byte { return append([]byte(nil), b...) }

// finishInfo returns the Info for EventFinish: the raw stop reason, any
// trailers and bounded Extra, or nil when there is none.
func (s *stream) finishInfo(raw string) *fantasy.ResponseInfo {
	return wire.FinishInfo(&s.fin, raw, "", wire.DrainTrailer(s.resp), s.extra, s.capture)
}

// replyError reports a 200 reply that is no message: an error body that
// came with a 200 status or a content type that hid it,
// {"type":"error","error":{...}}, or some gateway's JSON
// ({"message":"Unauthorized"}). Either would otherwise replay as an empty
// message.
func replyError(r *Response, reply []byte) *fantasy.Error {
	raw, ok := r.Extra["error"]
	if !ok || raw.Kind() == 'n' || r.Type != "error" && (r.ID != "" || len(r.Content) > 0) {
		if r.ID != "" || r.Content != nil || r.StopReason != "" {
			return nil
		}
		raw = reply
	}
	d := parseDetail(raw)
	fe := streamError(&d)
	fe.Body = reply
	return fe
}
