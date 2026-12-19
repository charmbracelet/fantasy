package responses

import (
	"bytes"
	"cmp"
	"encoding/json/jsontext"
	"net/http"
	"slices"
	"strings"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonr"
	"charm.land/fantasy/v2/sse"
	"charm.land/fantasy/v2/transport"
)

// maxItems bounds output_index so a hostile stream cannot make the client
// allocate without limit.
const maxItems = 1 << 16

// item is the client's state for one output item.
type item struct {
	part    int // index in the final message; -1 for items not surfaced
	kind    fantasy.PartKind
	open    bool
	id      string // item id: rs_, fc_, msg_
	callID  string
	name    string
	typ     string           // provider item type
	enc     string           // encrypted_content from output_item.added
	raw     []byte           // provider item as added
	text    []byte           // text, reasoning or arguments so far
	summary int              // reasoning summary parts seen
	annots  []jsontext.Value // text part's annotations, as annotation.added sent them
}

// stream turns wire events into fantasy events. The non-streaming path
// replays a Response through it, so both emit the same events.
type stream struct {
	// fin is the Info of EventFinish, a field so finishing does not
	// allocate.
	fin    fantasy.ResponseInfo
	model  string // requested model, used for Producer
	header http.Header
	resp   *http.Response

	started  bool
	producer string
	capture  bool                      // Options.CaptureExtra; off costs nothing
	extra    map[string]jsontext.Value // bounded response-level members so far
	items    []item
	nparts   int
	calls    int
	refused  bool
	done     bool
	err      error
	data     []byte // current event payload, for error bodies
}

// start emits EventStart once. Producer uses the requested model so replay
// matches what the caller asks for next time; the served model goes in
// Info.Model.
func (s *stream) start(yield func(fantasy.Event, error) bool, id, model string) bool {
	if s.started {
		return true
	}
	s.started = true
	s.producer = fantasy.ProducerOf(API, cmp.Or(s.model, model))
	var extra map[string]jsontext.Value
	if s.capture {
		extra = jsonr.CloneInfo(s.extra)
	}
	return yield(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: id, Model: cmp.Or(model, s.model), Header: s.header, Extra: extra}}, nil)
}

// noteResponse merges a response object's bounded top-level members into
// the stream's response-level Extra. Only with CaptureExtra.
func (s *stream) noteResponse(r *Response) {
	if !s.capture {
		return
	}
	jsonr.MergeInfo(&s.extra, r.infoExtra, true)
	jsonr.MergeInfo(&s.extra, r.Extra, true)
}

// handle processes one event and reports whether to keep going.
func (s *stream) handle(e *StreamEvent, yield func(fantasy.Event, error) bool) bool {
	switch e.Type {
	case EventCreated, EventInProgress, EventQueued:
		s.noteResponse(&e.Response)
		return s.start(yield, e.Response.ID, e.Response.Model)
	case EventItemAdded:
		return s.start(yield, "", "") && s.itemAdded(e.OutputIndex, &e.Item, yield)
	case EventItemDone:
		return s.start(yield, "", "") && s.itemDone(e.OutputIndex, &e.Item, true, yield)
	case EventTextDelta:
		return s.delta(e, fantasy.PartText, yield)
	case EventRefusalDelta:
		s.refused = true
		return s.delta(e, fantasy.PartText, yield)
	case EventSummaryTextDelta, EventReasoningTextDelta:
		return s.delta(e, fantasy.PartReasoning, yield)
	case EventArgumentsDelta:
		return s.delta(e, fantasy.PartToolCall, yield)
	case EventAnnotationAdded:
		// Reported with the text part at its end; the final item is
		// consulted there too. A null annotation adds nothing.
		if b := s.open(e.OutputIndex, fantasy.PartText); b != nil && e.Annotation.Kind() != 0 && e.Annotation.Kind() != 'n' {
			b.annots = append(b.annots, e.Annotation)
		}
		return true
	case EventSummaryPartAdded:
		// Summary parts are paragraphs of one reasoning part.
		if b := s.open(e.OutputIndex, fantasy.PartReasoning); b != nil {
			b.summary++
			if b.summary > 1 && len(b.text) > 0 {
				e.Delta = "\n\n"
				return s.delta(e, fantasy.PartReasoning, yield)
			}
		}
		return true
	case EventCompleted, EventIncomplete:
		s.noteResponse(&e.Response)
		return s.start(yield, e.Response.ID, e.Response.Model) && s.finish(e, yield)
	case EventFailed:
		s.err = streamError(&e.Response.Error, s.data)
		return false
	case EventError:
		s.err = streamError(&e.Error, s.data)
		return false
	}
	return true // content parts, *.done text events, tool progress, future types
}

func (s *stream) open(i int, kind fantasy.PartKind) *item {
	if i < 0 || i >= len(s.items) {
		return nil
	}
	b := &s.items[i]
	if !b.open || b.part < 0 || b.kind != kind {
		return nil
	}
	return b
}

func (s *stream) delta(e *StreamEvent, kind fantasy.PartKind, yield func(fantasy.Event, error) bool) bool {
	b := s.open(e.OutputIndex, kind)
	if b == nil || e.Delta == "" {
		return true
	}
	b.text = jsonr.AppendGrow(b.text, e.Delta)
	ev := fantasy.Event{Index: b.part, Delta: e.Delta}
	switch kind {
	case fantasy.PartText:
		ev.Kind = fantasy.EventTextDelta
	case fantasy.PartReasoning:
		ev.Kind = fantasy.EventReasoningDelta
	default:
		ev.Kind = fantasy.EventToolInputDelta
	}
	return yield(ev, nil)
}

func (s *stream) itemAdded(i int, it *Item, yield func(fantasy.Event, error) bool) bool {
	if i < 0 || i >= maxItems {
		s.err = &fantasy.Error{Kind: fantasy.ErrUnknown, API: API, Message: "output_index out of range"}
		return false
	}
	if i >= len(s.items) {
		s.items = slices.Grow(s.items, i+1-len(s.items))[:i+1]
	}
	b := &s.items[i]
	if b.open {
		s.err = &fantasy.Error{Kind: fantasy.ErrUnknown, API: API, Message: "output item added twice"}
		return false
	}
	*b = item{part: -1, open: true, id: it.ID}
	p := &fantasy.Part{}
	switch it.Type {
	case ItemMessage:
		p.Kind = fantasy.PartText
	case ItemReasoning:
		p.Kind = fantasy.PartReasoning
		b.enc = it.EncryptedContent
	case ItemFunctionCall:
		p.Kind = fantasy.PartToolCall
		b.callID, b.name = cmp.Or(it.CallID, it.ID), it.Name
		p.ToolCall = &fantasy.ToolCall{ID: b.callID, ItemID: it.ID, Name: b.name}
	default:
		if len(it.Raw) == 0 {
			return true // nothing a client can replay
		}
		// Built-in tool items (web_search_call, ...) are replayed verbatim.
		p.Kind = fantasy.PartProvider
		b.typ, b.raw = it.Type, it.Raw
		p.Provider = &fantasy.Provider{Producer: s.producer, Type: it.Type}
	}
	b.kind = p.Kind
	b.part = s.nparts
	s.nparts++
	return yield(fantasy.Event{Kind: fantasy.EventPartStart, Index: b.part, Part: p}, nil)
}

// itemDone closes item i with the final item it. complete is false when
// the response ended with the item still open: a cut-off item.
func (s *stream) itemDone(i int, it *Item, complete bool, yield func(fantasy.Event, error) bool) bool {
	if i < 0 || i >= len(s.items) || !s.items[i].open {
		// Some servers send done without added; treat it as both.
		if !s.itemAdded(i, it, yield) {
			return false
		}
	}
	b := &s.items[i]
	b.open = false
	if b.part < 0 {
		return true
	}
	// The final item is the source of truth for text the stream skipped
	// (non-streaming replies, servers that send no deltas).
	if len(b.text) == 0 {
		var final string
		switch b.kind {
		case fantasy.PartText:
			final = it.Content.String()
			if hasRefusal(it.Content.Parts) {
				s.refused = true
			}
		case fantasy.PartReasoning:
			final = reasoningText(it)
		case fantasy.PartToolCall:
			final = it.Arguments
		}
		if final != "" {
			b.open = true
			ok := s.delta(&StreamEvent{OutputIndex: i, Delta: final}, b.kind, yield)
			b.open = false
			if !ok {
				return false
			}
		}
	}
	p := &fantasy.Part{Kind: b.kind}
	switch b.kind {
	case fantasy.PartText:
		p.Text = string(b.text)
		// As with text, the final item is the source of truth; the
		// annotation.added events stand in for a cut-off item.
		annots := b.annots
		if final, carried := partAnnotations(it.Content.Parts); carried {
			annots = final
		}
		p.Annotations = toAnnotations(annots, s.producer)
	case fantasy.PartReasoning:
		r := &fantasy.Reasoning{Text: string(b.text), Producer: s.producer}
		if id := cmp.Or(it.ID, b.id); id != "" {
			r.ID = id
		}
		if enc := cmp.Or(it.EncryptedContent, b.enc); enc != "" {
			r.Encrypted = []byte(enc)
		}
		p.Reasoning = r
	case fantasy.PartToolCall:
		tc := &fantasy.ToolCall{ID: b.callID, ItemID: cmp.Or(it.ID, b.id), Name: b.name, Input: b.text}
		switch {
		case !complete || it.Status == "incomplete" || len(b.text) > 0 && !jsontext.Value(b.text).IsValid():
			// Cut off or malformed: the arguments as a JSON string, so a
			// truncated call never looks like a valid call.
			tc.Input, _ = jsontext.AppendQuote(nil, b.text)
			tc.Invalid = true
		case len(b.text) == 0:
			tc.Input = jsontext.Value("{}")
		}
		s.calls++
		p.ToolCall = tc
	case fantasy.PartProvider:
		data := it.Raw
		if len(data) == 0 {
			data = b.raw
		}
		p.Provider = &fantasy.Provider{Producer: s.producer, Type: b.typ, Data: data}
	}
	b.text, b.raw, b.annots = nil, nil, nil // ownership moved to the part
	return yield(fantasy.Event{Kind: fantasy.EventPartEnd, Index: b.part, Part: p}, nil)
}

func hasRefusal(ps []ContentPart) bool {
	for _, p := range ps {
		if p.Type == PartRefusal {
			return true
		}
	}
	return false
}

// reasoningText is a reasoning item's summary paragraphs, or its
// reasoning_text content when there is no summary.
func reasoningText(it *Item) string {
	var b strings.Builder
	for _, p := range it.Summary {
		if p.Text == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(p.Text)
	}
	if b.Len() == 0 {
		return it.Content.String()
	}
	return b.String()
}

// finishReason maps a terminal response. calls is the number of function
// calls in it; refused reports a refusal.
func finishReason(r *Response, calls int, refused bool) fantasy.FinishReason {
	switch r.Status {
	case "incomplete":
		switch r.IncompleteDetails.Reason {
		case "max_output_tokens", "max_tokens":
			return fantasy.FinishLength
		case "content_filter":
			return fantasy.FinishContentFilter
		}
		return fantasy.FinishUnknown
	case "", "completed":
		switch {
		case calls > 0:
			return fantasy.FinishToolCalls
		case refused:
			return fantasy.FinishContentFilter
		}
		return fantasy.FinishStop
	}
	return fantasy.FinishUnknown
}

// mapUsage converts wire usage; zero fields stay zero (not reported).
func mapUsage(u *Usage) fantasy.Usage {
	return fantasy.Usage{
		InputTokens:      u.InputTokens,
		CacheReadTokens:  u.InputTokensDetails.CachedTokens,
		CacheWriteTokens: u.InputTokensDetails.CacheWriteTokens,
		OutputTokens:     u.OutputTokens,
		ReasoningTokens:  u.OutputTokensDetails.ReasoningTokens,
	}
}

func (s *stream) finish(e *StreamEvent, yield func(fantasy.Event, error) bool) bool {
	r := &e.Response
	if r.Status == "" && e.Type == EventIncomplete {
		r.Status = "incomplete"
	}
	// An item still open here never got output_item.done: it was cut off.
	for i := range s.items {
		if s.items[i].open && !s.itemDone(i, &Item{}, false, yield) {
			return false
		}
	}
	if u := mapUsage(&r.Usage); u != (fantasy.Usage{}) && !yield(fantasy.Event{Kind: fantasy.EventUsage, Usage: &u}, nil) {
		return false
	}
	s.done = true
	raw := r.IncompleteDetails.Reason
	if raw == "" {
		raw = r.Status
	}
	yield(fantasy.Event{Kind: fantasy.EventFinish, Finish: finishReason(r, s.calls, s.refused), Info: s.finishInfo(raw)}, nil)
	return false
}

// run decodes src to the end, then reports any error that stopped it.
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
		data := src.Data()
		if len(data) == 0 || data[0] != '{' {
			// Bedrock ends with [DONE]; servers pad it with whitespace.
			if t := bytes.TrimSpace(data); len(t) == 0 || string(t) == "[DONE]" {
				continue
			}
		}
		if err := dec.decode(data, &ev); err != nil {
			s.err = &fantasy.Error{Kind: fantasy.ErrUnknown, API: API, Message: "malformed stream event", Body: clone(data), Cause: err}
			break
		}
		s.data = data
		if !s.handle(&ev, yield) {
			if s.err == nil {
				return // finished, or the consumer stopped
			}
			break
		}
	}
	if s.err == nil {
		if err := src.Err(); err != nil {
			s.err = transport.NetError(API, err)
		} else {
			s.err = &fantasy.Error{Kind: fantasy.ErrTransient, API: API, Message: "stream ended before response.completed"}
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

// replay feeds a whole response through the stream machinery.
func (s *stream) replay(r *Response, yield func(fantasy.Event, error) bool) {
	// An error body served with a 200 or a content type that hid it
	// would otherwise replay as an empty response.
	if r.Error != (ErrorBody{}) && len(r.Output) == 0 && r.Status != "failed" {
		yield(fantasy.Event{}, s.fail(streamError(&r.Error, nil)))
		return
	}
	s.noteResponse(r)
	ok := s.start(yield, r.ID, r.Model)
	for i := range r.Output {
		if !ok {
			return
		}
		it := &r.Output[i]
		added := Item{Type: it.Type, ID: it.ID, CallID: it.CallID, Name: it.Name, EncryptedContent: it.EncryptedContent, Raw: it.Raw}
		ok = s.itemAdded(i, &added, yield) && s.itemDone(i, it, true, yield)
	}
	if !ok {
		if s.err != nil {
			yield(fantasy.Event{}, s.fail(s.err))
		}
		return
	}
	ev := StreamEvent{Type: EventCompleted, Response: *r}
	switch r.Status {
	case "incomplete":
		ev.Type = EventIncomplete
	case "failed":
		ev.Type = EventFailed
	}
	if !s.handle(&ev, yield) && s.err != nil {
		yield(fantasy.Event{}, s.fail(s.err))
	}
}

func clone(b []byte) []byte { return append([]byte(nil), b...) }

// finishInfo returns the Info for EventFinish: the raw stop reason, any
// trailers and the response's bounded Extra, or nil when there is none.
func (s *stream) finishInfo(raw string) *fantasy.ResponseInfo {
	var trailer http.Header
	if s.resp != nil && len(s.resp.Trailer) > 0 {
		trailer = s.resp.Trailer
	}
	if raw == "" && trailer == nil && len(s.extra) == 0 {
		return nil
	}
	if s.capture {
		s.fin = fantasy.ResponseInfo{FinishRaw: raw, Trailer: trailer, Extra: jsonr.CloneInfo(s.extra)}
	} else {
		s.fin = fantasy.ResponseInfo{FinishRaw: raw, Trailer: trailer}
	}
	return &s.fin
}
