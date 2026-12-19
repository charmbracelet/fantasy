package converse

import (
	"encoding/json/jsontext"
	"net/http"
	"slices"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonr"
	"charm.land/fantasy/v2/sse"
	"charm.land/fantasy/v2/transport"
)

// block is the client's state for one wire content block.
type block struct {
	part int // index in the final message; -1 until it has content
	kind fantasy.PartKind
	open bool // surfaced and not stopped
	done bool // stopped; later deltas are dropped
	id   string
	name string
	text []byte // text, reasoning or tool input JSON
	sig  []byte
	red  []byte // redacted reasoning
}

// stream turns wire events into fantasy events. It serves the eventstream
// path and the non-streaming path, which replays a Response through it.
type stream struct {
	// fin is the Info of EventFinish, a field so finishing does not
	// allocate.
	fin    fantasy.ResponseInfo
	model  string
	header http.Header
	resp   *http.Response

	started  bool
	producer string
	capture  bool                      // Options.CaptureExtra; off costs nothing
	extra    map[string]jsontext.Value // bounded response-level members so far
	blocks   []block
	nparts   int
	stop     string
	stopped  bool // messageStop seen
	held     int  // 1 + wire index of a stopped tool call awaiting messageStop; 0 = none
	err      error
}

// finishReason maps a stopReason. The malformed_* reasons are FinishUnknown:
// the turn failed without a cleaner category.
func finishReason(stop string) fantasy.FinishReason {
	switch stop {
	case StopEndTurn, StopSequence:
		return fantasy.FinishStop
	case StopMaxTokens, StopContextWindowExceeded:
		return fantasy.FinishLength
	case StopToolUse:
		return fantasy.FinishToolCalls
	case StopContentFiltered, StopGuardrailIntervened:
		return fantasy.FinishContentFilter
	}
	return fantasy.FinishUnknown
}

// malformedMessage explains a malformed stop reason, which Converse sends
// without any text of its own.
func malformedMessage(stop string) string {
	switch stop {
	case StopMalformedModelOutput:
		return "the model produced malformed output; retry the request"
	case StopMalformedToolUse:
		return "the model failed to produce a valid tool call; retry the request"
	}
	return ""
}

// start emits EventStart once. Converse does not name the served model, so
// Info.Model is the requested one and Info.ID the request id
// (transport.RequestID: X-Amzn-Requestid on Bedrock).
func (s *stream) start(yield func(fantasy.Event, error) bool) bool {
	if s.started {
		return true
	}
	s.started = true
	s.producer = fantasy.ProducerOf(API, s.model)
	info := &fantasy.ResponseInfo{Model: s.model, Header: s.header}
	if s.capture {
		info.Extra = jsonr.CloneInfo(s.extra)
	}
	if s.header != nil {
		info.ID = transport.RequestID(s.header)
	}
	return yield(fantasy.Event{Kind: fantasy.EventStart, Info: info}, nil)
}

// handle processes one event and reports whether to keep going.
func (s *stream) handle(e *StreamEvent, yield func(fantasy.Event, error) bool) bool {
	if s.capture {
		jsonr.MergeInfo(&s.extra, e.infoExtra, true)
	}
	if !s.start(yield) {
		return false
	}
	if s.stopped && e.Type != EventMetadata {
		// Only usage may follow messageStop; anything else would reopen a
		// finished message.
		s.err = &fantasy.Error{Kind: fantasy.ErrUnknown, API: API, Message: "event " + e.Type + " after messageStop"}
		return false
	}
	if s.held > 0 && e.Type != EventMessageStop && !s.release(false, yield) {
		return false
	}
	switch e.Type {
	case EventContentBlockStart:
		b := s.block(e.ContentBlockIndex)
		if b == nil {
			return false
		}
		t := &e.Start.ToolUse
		if t.ToolUseID == "" && t.Name == "" {
			return true // server tool results and images are not modeled
		}
		b.id, b.name = t.ToolUseID, t.Name
		return s.open(b, fantasy.PartToolCall, yield)
	case EventContentBlockDelta:
		return s.delta(e, yield)
	case EventContentBlockStop:
		i := e.ContentBlockIndex
		if i < 0 || i >= len(s.blocks) {
			return true
		}
		if b := &s.blocks[i]; b.open && b.kind == fantasy.PartToolCall {
			// Bedrock stops a tool block cut by maxTokens like a finished
			// one; only messageStop tells them apart.
			b.done, s.held = true, i+1
			return true
		}
		return s.blockStop(&s.blocks[i], false, yield)
	case EventMessageStop:
		s.stop, s.stopped = e.StopReason, true
		if s.held > 0 && !s.release(finishReason(s.stop) == fantasy.FinishLength, yield) {
			return false
		}
		return s.closeAll(yield)
	case EventMetadata:
		return s.usage(&e.Usage, yield)
	}
	return true // messageStart and future event types
}

// block returns the state for wire index i, growing the table.
func (s *stream) block(i int) *block {
	if i < 0 || i > 1<<16 {
		s.err = &fantasy.Error{Kind: fantasy.ErrUnknown, API: API, Message: "content block index out of range"}
		return nil
	}
	if i >= len(s.blocks) {
		n := len(s.blocks)
		s.blocks = slices.Grow(s.blocks, i+1-n)[:i+1]
		for j := n; j <= i; j++ {
			s.blocks[j] = block{part: -1}
		}
	}
	return &s.blocks[i]
}

// open surfaces b as the next part. Text and reasoning blocks have no
// start event, so they open on their first delta with content; empty
// blocks (gpt-oss sends one) never become parts.
func (s *stream) open(b *block, kind fantasy.PartKind, yield func(fantasy.Event, error) bool) bool {
	if b.part >= 0 {
		if b.kind != kind {
			s.err = &fantasy.Error{Kind: fantasy.ErrUnknown, API: API, Message: "content block changed type"}
			return false
		}
		return true
	}
	if b.done {
		return true
	}
	b.kind, b.open, b.part = kind, true, s.nparts
	s.nparts++
	p := &fantasy.Part{Kind: kind}
	if kind == fantasy.PartToolCall {
		p.ToolCall = &fantasy.ToolCall{ID: b.id, Name: b.name}
	}
	return yield(fantasy.Event{Kind: fantasy.EventPartStart, Index: b.part, Part: p}, nil)
}

func (s *stream) delta(e *StreamEvent, yield func(fantasy.Event, error) bool) bool {
	b := s.block(e.ContentBlockIndex)
	if b == nil {
		return false
	}
	d := &e.Delta
	ev := fantasy.Event{}
	switch d.kind {
	case deltaText:
		if d.Text == "" {
			return true
		}
		ev.Kind, ev.Delta = fantasy.EventTextDelta, d.Text
		if !s.open(b, fantasy.PartText, yield) {
			return false
		}
	case deltaToolUse:
		if b.kind != fantasy.PartToolCall || d.ToolUse.Input == "" {
			return true // input without a toolUse start has no call to attach to
		}
		ev.Kind, ev.Delta = fantasy.EventToolInputDelta, d.ToolUse.Input
	case deltaReasoning:
		r := &d.ReasoningContent
		if r.Text == "" && r.Signature == "" && len(r.RedactedContent) == 0 {
			return true
		}
		if !s.open(b, fantasy.PartReasoning, yield) {
			return false
		}
		b.sig = append(b.sig, r.Signature...)
		b.red = append(b.red, r.RedactedContent...)
		if r.Text == "" {
			return true
		}
		ev.Kind, ev.Delta = fantasy.EventReasoningDelta, r.Text
	default:
		return true
	}
	if !b.open {
		return true
	}
	ev.Index = b.part
	b.text = jsonr.AppendGrow(b.text, ev.Delta)
	return yield(ev, nil)
}

// blockStop closes b. A tool call closed by messageStop or the end of the
// stream (cut) never finished its input, so it is marked Invalid.
func (s *stream) blockStop(b *block, cut bool, yield func(fantasy.Event, error) bool) bool {
	b.done = true
	if !b.open {
		return true
	}
	b.open = false
	p := &fantasy.Part{Kind: b.kind}
	switch b.kind {
	case fantasy.PartText:
		p.Text = string(b.text)
	case fantasy.PartReasoning:
		r := &fantasy.Reasoning{Text: string(b.text), Producer: s.producer}
		if len(b.sig) > 0 {
			r.Signature = b.sig
		}
		if len(b.red) > 0 {
			r.Encrypted = b.red
		}
		p.Reasoning = r
	case fantasy.PartToolCall:
		tc := &fantasy.ToolCall{ID: b.id, Name: b.name, Input: b.text}
		switch {
		case cut || (len(b.text) > 0 && !jsontext.Value(b.text).IsValid()):
			tc.Input, _ = jsontext.AppendQuote(nil, b.text)
			tc.Invalid = true
		case len(b.text) == 0:
			tc.Input = jsontext.Value("{}")
		}
		p.ToolCall = tc
	}
	b.text, b.sig, b.red = nil, nil, nil // ownership moved to the part
	return yield(fantasy.Event{Kind: fantasy.EventPartEnd, Index: b.part, Part: p}, nil)
}

// release ends the held tool call; cut marks it truncated.
func (s *stream) release(cut bool, yield func(fantasy.Event, error) bool) bool {
	b := &s.blocks[s.held-1]
	s.held = 0
	return s.blockStop(b, cut, yield)
}

// closeAll ends every open block in part order.
func (s *stream) closeAll(yield func(fantasy.Event, error) bool) bool {
	for i := range s.blocks {
		if !s.blockStop(&s.blocks[i], true, yield) {
			return false
		}
	}
	return true
}

// usage reports the metadata counters, folding the cache counters into
// InputTokens: Converse's inputTokens excludes them.
func (s *stream) usage(u *Usage, yield func(fantasy.Event, error) bool) bool {
	out := fantasy.Usage{
		InputTokens:      u.InputTokens + u.CacheReadInputTokens + u.CacheWriteInputTokens,
		CacheReadTokens:  u.CacheReadInputTokens,
		CacheWriteTokens: u.CacheWriteInputTokens,
		OutputTokens:     u.OutputTokens,
	}
	if out == (fantasy.Usage{}) {
		return true
	}
	return yield(fantasy.Event{Kind: fantasy.EventUsage, Usage: &out}, nil)
}

// finish emits EventFinish. Converse sends metadata after messageStop, so
// the stream finishes at its end rather than at messageStop.
func (s *stream) finish(yield func(fantasy.Event, error) bool) {
	yield(fantasy.Event{Kind: fantasy.EventFinish, Finish: finishReason(s.stop), Info: s.finishInfo(s.stop, malformedMessage(s.stop))}, nil)
}

// run decodes src to the end, then finishes or reports what stopped it.
func (s *stream) run(src sse.Source, yield func(fantasy.Event, error) bool) {
	var (
		dec = eventDecoder{capture: s.capture}
		ev  StreamEvent
	)
	ka, _ := src.(sse.Commenter)
	for src.Next() {
		if ka != nil && ka.Comment() {
			if !yield(fantasy.Event{Kind: fantasy.EventKeepalive}, nil) {
				return
			}
			continue
		}
		typ := eventType(src.Event())
		if typ == "" {
			continue
		}
		if err := dec.decode(typ, src.Data(), &ev); err != nil {
			s.err = &fantasy.Error{Kind: fantasy.ErrUnknown, API: API, Message: "malformed stream event", Body: clone(src.Data()), Cause: err}
			break
		}
		if !s.handle(&ev, yield) {
			if s.err == nil {
				return // the consumer stopped
			}
			if fe, ok := s.err.(*fantasy.Error); ok && fe.Body == nil {
				fe.Body = clone(src.Data())
			}
			break
		}
	}
	if s.err == nil {
		switch err := src.Err(); {
		case err != nil:
			s.err = transport.NetError(API, err)
		case !s.stopped:
			s.err = &fantasy.Error{Kind: fantasy.ErrTransient, API: API, Message: "stream ended before messageStop"}
		case s.start(yield):
			s.finish(yield)
			return
		default:
			return
		}
	}
	yield(fantasy.Event{}, s.fail(s.err))
}

// fail completes an error that ends the stream with the response's
// headers and request id, as status errors carry them.
func (s *stream) fail(err error) error {
	if fe, ok := err.(*fantasy.Error); ok && s.header != nil {
		if fe.Header == nil {
			fe.Header = s.header
		}
		if fe.RequestID == "" {
			fe.RequestID = transport.RequestID(s.header)
		}
	}
	return err
}

// replay feeds a non-streaming response through the stream machinery so
// both paths emit identical events.
func (s *stream) replay(r *Response, yield func(fantasy.Event, error) bool) {
	if s.capture {
		jsonr.MergeInfo(&s.extra, r.Extra, true)
	}
	var ev StreamEvent
	emit := func(typ string, i int) bool {
		ev.Type, ev.ContentBlockIndex = typ, i
		ok := s.handle(&ev, yield)
		if !ok && s.err != nil {
			yield(fantasy.Event{}, s.fail(s.err))
		}
		ev = StreamEvent{}
		return ok
	}
	ev.Role = r.Output.Message.Role
	if !emit(EventMessageStart, 0) {
		return
	}
	for i := range r.Output.Message.Content {
		cb := &r.Output.Message.Content[i]
		switch {
		case cb.ToolUse != nil:
			ev.Start.ToolUse = ToolUseStart{ToolUseID: cb.ToolUse.ToolUseID, Name: cb.ToolUse.Name}
			if !emit(EventContentBlockStart, i) {
				return
			}
			ev.Delta = BlockDelta{kind: deltaToolUse, ToolUse: ToolUseDelta{Input: string(cb.ToolUse.Input)}}
		case cb.ReasoningContent != nil:
			ev.Delta.kind = deltaReasoning
			if t := cb.ReasoningContent.ReasoningText; t != nil {
				ev.Delta.ReasoningContent = ReasoningDelta{Text: t.Text, Signature: t.Signature}
			}
			ev.Delta.ReasoningContent.RedactedContent = cb.ReasoningContent.RedactedContent
		case cb.isText():
			ev.Delta = BlockDelta{kind: deltaText, Text: cb.Text}
		}
		if !emit(EventContentBlockDelta, i) || !emit(EventContentBlockStop, i) {
			return
		}
	}
	ev.StopReason = r.StopReason
	if !emit(EventMessageStop, 0) {
		return
	}
	ev.Usage = r.Usage
	if emit(EventMetadata, 0) {
		s.finish(yield)
	}
}

func clone(b []byte) []byte { return append([]byte(nil), b...) }

// finishInfo returns the Info for EventFinish: the raw stop reason,
// finish message, trailers and bounded Extra, or nil when there is none.
func (s *stream) finishInfo(raw, msg string) *fantasy.ResponseInfo {
	var trailer http.Header
	if s.resp != nil && len(s.resp.Trailer) > 0 {
		trailer = s.resp.Trailer
	}
	if raw == "" && msg == "" && trailer == nil && len(s.extra) == 0 {
		return nil
	}
	if s.capture {
		s.fin = fantasy.ResponseInfo{FinishRaw: raw, FinishMessage: msg, Trailer: trailer, Extra: jsonr.CloneInfo(s.extra)}
	} else {
		s.fin = fantasy.ResponseInfo{FinishRaw: raw, FinishMessage: msg, Trailer: trailer}
	}
	return &s.fin
}
