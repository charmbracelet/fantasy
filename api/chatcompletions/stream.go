package chatcompletions

import (
	"bytes"
	"cmp"
	"encoding/json/jsontext"
	"net/http"
	"strconv"
	"strings"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonr"
	"charm.land/fantasy/v2/internal/wire"
	"charm.land/fantasy/v2/sse"
)

type part struct {
	kind fantasy.PartKind
	text strings.Builder
	done bool
	id   string // tool call id, or reasoning item id
	name string
	// Reasoning from Delta.ReasoningParts; producer "" means the stream's.
	producer       string
	sig, encrypted []byte
	input          jsontext.Value // normalized tool input, set at finish
	invalid        bool
}

type stream struct {
	// fin is the Info of EventFinish, a field so finishing does not
	// allocate.
	fin      fantasy.ResponseInfo
	producer string
	header   http.Header
	yield    func(fantasy.Event, error) bool
	trailer  func() http.Header

	dec     ChunkDecoder
	chunk   Chunk
	started bool
	stopped bool // the consumer broke out, or an error ended the stream

	capture   bool                      // Request.CaptureExtra; off costs nothing
	extra     map[string]jsontext.Value // bounded top-level chunk members
	parts     []*part
	ended     int // parts[:ended] have had PartEnd
	text      int // open text part, -1 if none
	reasoning int // open reasoning part, -1 if none
	tools     tracker
	finish    string
	refused   bool         // the model streamed a refusal
	tags      *tagSplitter // nil unless Options.ReasoningTags is set
}

func newStream(model string, header http.Header, yield func(fantasy.Event, error) bool, capture bool) *stream {
	s := &stream{
		producer:  fantasy.ProducerOf(API, model),
		header:    header,
		yield:     yield,
		capture:   capture,
		text:      -1,
		reasoning: -1,
		tools:     tracker{latest: -1},
	}
	if capture {
		s.dec.topExtra = &s.extra
	}
	return s
}

func (s *stream) emit(ev fantasy.Event) bool {
	if s.stopped {
		return false
	}
	if !s.yield(ev, nil) {
		s.stopped = true
	}
	return !s.stopped
}

// fail ends the stream with err. Errors found after the response arrived
// carry its Header and request id, as status errors do.
func (s *stream) fail(err error) {
	if s.stopped {
		return
	}
	s.yield(fantasy.Event{}, wire.AnnotateError(err, s.header))
	s.stopped = true
}

// run reads src to the end. With a nil src it handles reply instead: a
// whole non-streamed body, which some servers send despite stream:true.
// trailer, when set, is called once the stream ended well; it may read the
// rest of the body.
//
// Comment lines from a source that reports them (sse.Commenter) become
// EventKeepalive. No event is read after [DONE], so none follows the end.
func (s *stream) run(src sse.Source, reply []byte, trailer func() http.Header) {
	s.trailer = trailer
	comments, _ := src.(sse.Commenter)
	for !s.stopped {
		data := reply
		if src != nil {
			if !src.Next() {
				break
			}
			if comments != nil && comments.Comment() {
				if !s.emit(fantasy.Event{Kind: fantasy.EventKeepalive}) {
					return
				}
				continue
			}
			data = src.Data()
			if string(src.Event()) == "error" {
				s.fail(streamError(data))
				return
			}
		} else if reply == nil {
			break
		}
		reply = nil
		data = bytes.TrimSpace(data)
		// Keep-alives, blank events and [DONE] carry no JSON object.
		if len(data) == 0 || data[0] != '{' {
			if string(data) == "[DONE]" {
				break
			}
			continue
		}
		if err := s.dec.Decode(data, &s.chunk); err != nil {
			s.fail(&fantasy.Error{Kind: fantasy.ErrUnknown, API: API, Message: "malformed stream chunk", Body: bytes.Clone(data), Cause: err})
			return
		}
		if s.chunk.Error != nil {
			s.fail(chunkError(s.chunk.Error, data))
			return
		}
		// A whole reply with no id, choices or usage is some gateway's JSON
		// ({"message":"Unauthorized"}), not a completion cut short.
		if src == nil && s.chunk.ID == "" && len(s.chunk.Choices) == 0 && s.chunk.Usage == nil {
			s.fail(foreignReply(data))
			return
		}
		if !s.handle(&s.chunk) {
			return
		}
	}
	if s.stopped {
		return
	}
	if src != nil {
		if err := src.Err(); err != nil {
			s.fail(netError(err))
			return
		}
	}
	s.finishStream()
}

func (s *stream) handle(c *Chunk) bool {
	if !s.started {
		if c.ID == "" && c.Model == "" && c.Object == "" && c.Created == 0 && len(c.Choices) == 0 && c.Usage == nil {
			return true // Azure's prompt_filter_results preamble
		}
		s.started = true
		var extra map[string]jsontext.Value
		if s.capture {
			extra = jsonr.CloneInfo(s.extra)
		}
		if !s.emit(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: c.ID, Model: c.Model, Header: s.header, Extra: extra}}) {
			return false
		}
	}
	for i := range c.Choices {
		ch := &c.Choices[i]
		if ch.Index != 0 {
			continue // n > 1 is not supported; keep the first choice
		}
		if ch.FinishReason != "" {
			s.finish = ch.FinishReason
		}
		d := &ch.Delta
		// Reasoning before content: batching servers put the reasoning tail
		// and the first answer token in one delta.
		if len(d.ReasoningParts) > 0 {
			for j := range d.ReasoningParts {
				if !s.settle() || !s.reasoningPiece(&d.ReasoningParts[j]) {
					return false
				}
			}
		} else if t := d.thinking(); t != "" && (!s.settle() || !s.appendText(fantasy.PartReasoning, t)) {
			return false
		}
		if d.Content != "" {
			if s.tags != nil {
				if !s.tags.split(d.Content, s) {
					return false
				}
			} else if !s.appendText(fantasy.PartText, d.Content) {
				return false
			}
		}
		if d.Refusal != "" {
			s.refused = true
			if !s.settle() || !s.appendText(fantasy.PartText, d.Refusal) {
				return false
			}
		}
		for j := range d.ToolCalls {
			if !s.settle() || !s.toolDelta(&d.ToolCalls[j]) {
				return false
			}
		}
	}
	if u := c.Usage; u != nil {
		if fu := mapUsage(u); !fu.IsZero() {
			return s.emit(fantasy.Event{Kind: fantasy.EventUsage, Usage: &fu})
		}
	}
	return true
}

// appendText adds a text or reasoning delta, opening a part as needed. A
// switch between text and reasoning closes the other kind's part.
func (s *stream) appendText(kind fantasy.PartKind, delta string) bool {
	open, other := &s.text, &s.reasoning
	ev := fantasy.EventTextDelta
	if kind == fantasy.PartReasoning {
		open, other = &s.reasoning, &s.text
		ev = fantasy.EventReasoningDelta
	}
	if *other >= 0 {
		s.parts[*other].done = true
		*other = -1
		if !s.flush() {
			return false
		}
	}
	if *open < 0 {
		*open = len(s.parts)
		s.parts = append(s.parts, &part{kind: kind})
		if !s.emit(fantasy.Event{Kind: fantasy.EventPartStart, Index: *open, Part: &fantasy.Part{Kind: kind}}) {
			return false
		}
	}
	if delta == "" {
		return true
	}
	p := s.parts[*open]
	p.text.Grow(len(delta))
	p.text.WriteString(delta)
	return s.emit(fantasy.Event{Kind: ev, Index: *open, Delta: delta})
}

// reasoningPiece extends the open reasoning part when r has its producer
// and no other id, else starts a new one; a piece carrying Signature or
// Encrypted completes the part, so the next piece starts another.
func (s *stream) reasoningPiece(r *fantasy.Reasoning) bool {
	if r.Text == "" && len(r.Signature) == 0 && len(r.Encrypted) == 0 {
		return true
	}
	if at := s.reasoning; at >= 0 && (cmp.Or(s.parts[at].producer, s.producer) != r.Producer ||
		s.parts[at].id != "" && r.ID != "" && s.parts[at].id != r.ID) {
		s.parts[at].done = true
		s.reasoning = -1
		if !s.flush() {
			return false
		}
	}
	if !s.appendText(fantasy.PartReasoning, r.Text) {
		return false
	}
	p := s.parts[s.reasoning]
	p.producer = r.Producer
	if r.ID != "" {
		p.id = r.ID
	}
	if len(r.Signature) == 0 && len(r.Encrypted) == 0 {
		return true
	}
	p.sig, p.encrypted = r.Signature, r.Encrypted
	p.done = true
	s.reasoning = -1
	return s.flush()
}

// settle resolves held-back tag text before a non-content event, so parts
// keep source order.
func (s *stream) settle() bool {
	return s.tags == nil || s.tags.settle(s)
}

// closeText marks open text and reasoning parts complete.
func (s *stream) closeText() bool {
	for _, p := range [...]*int{&s.reasoning, &s.text} {
		if *p >= 0 {
			s.parts[*p].done = true
			*p = -1
		}
	}
	return s.flush()
}

func (s *stream) toolDelta(tc *ToolCall) bool {
	at, ok := s.tools.route(tc)
	if !ok {
		return true // an empty opener; its id is remembered
	}
	if at < 0 {
		if !s.closeText() {
			return false
		}
		at = len(s.parts)
		id := s.tools.add(at, tc)
		s.parts = append(s.parts, &part{kind: fantasy.PartToolCall, id: id, name: tc.Function.Name})
		ev := fantasy.Event{Kind: fantasy.EventPartStart, Index: at, Part: &fantasy.Part{
			Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: id, Name: tc.Function.Name},
		}}
		if !s.emit(ev) {
			return false
		}
	}
	p := s.parts[at]
	if p.name == "" {
		p.name = tc.Function.Name
	}
	if a := tc.Function.Arguments; a != "" {
		s.tools.latest = at
		p.text.Grow(len(a))
		p.text.WriteString(a)
		return s.emit(fantasy.Event{Kind: fantasy.EventToolInputDelta, Index: at, Delta: a})
	}
	return true
}

// slot is the call at a wire index: its part, and the id the server gave it.
type slot struct {
	part int
	id   string
}

// tracker routes tool-call fragments to parts. Indexed fragments key on
// the index, but one that opens with another id and a name is another call:
// some servers send every call at index 0. Unindexed ones (Gemini's OpenAI endpoint sends each parallel
// call whole without an index) continue the call with the same server id,
// or the latest call when nameless, or else start a new call.
type tracker struct {
	byIndex map[int]slot   // wire index → the latest call at it
	byID    map[string]int // server id → first part with it
	pending map[int]string // ids from empty indexed openers
	order   []int          // tool parts in creation order
	latest  int            // last part created or extended, -1 if none
}

// route returns the part tc continues, or -1 for a new call. ok is false
// for an empty opener, which starts nothing yet.
func (t *tracker) route(tc *ToolCall) (at int, ok bool) {
	if tc.Index != nil {
		if c, ok := t.byIndex[*tc.Index]; ok {
			if c.id == "" || tc.ID == "" || tc.ID == c.id || tc.Function.Name == "" {
				return c.part, true
			}
			if at, ok := t.byID[tc.ID]; ok {
				return at, true
			}
			return -1, true
		}
	} else {
		if at, ok := t.byID[tc.ID]; ok && tc.ID != "" {
			return at, true
		}
		if tc.Function.Name == "" && t.latest >= 0 {
			return t.latest, true
		}
	}
	// Ollama and others send openers with neither name nor arguments.
	if tc.Function.Name == "" && tc.Function.Arguments == "" {
		if tc.ID != "" && tc.Index != nil {
			if t.pending == nil {
				t.pending = map[int]string{}
			}
			t.pending[*tc.Index] = tc.ID
		}
		return 0, false
	}
	return -1, true
}

// add records a new call at part at and returns its id.
func (t *tracker) add(at int, tc *ToolCall) string {
	id := tc.ID
	if tc.Index != nil {
		if t.byIndex == nil {
			t.byIndex = map[int]slot{}
		}
		if id == "" {
			id = t.pending[*tc.Index]
		}
		t.byIndex[*tc.Index] = slot{at, id}
	}
	if id != "" {
		if t.byID == nil {
			t.byID = map[string]int{}
		}
		if _, seen := t.byID[id]; !seen {
			t.byID[id] = at
		}
	} else {
		id = "tool-call-" + strconv.Itoa(len(t.order))
	}
	t.order = append(t.order, at)
	t.latest = at
	return id
}

// flush emits PartEnd for the completed prefix of parts, so ends arrive in
// index order even when a later part finished first.
func (s *stream) flush() bool {
	for s.ended < len(s.parts) && s.parts[s.ended].done {
		i := s.ended
		s.ended++
		if !s.emit(fantasy.Event{Kind: fantasy.EventPartEnd, Index: i, Part: s.complete(s.parts[i])}) {
			return false
		}
	}
	return true
}

func (s *stream) complete(p *part) *fantasy.Part {
	switch p.kind {
	case fantasy.PartReasoning:
		return &fantasy.Part{Kind: p.kind, Reasoning: &fantasy.Reasoning{Text: p.text.String(), Signature: p.sig, Encrypted: p.encrypted, ID: p.id, Producer: cmp.Or(p.producer, s.producer)}}
	case fantasy.PartToolCall:
		return &fantasy.Part{Kind: p.kind, ToolCall: &fantasy.ToolCall{ID: p.id, Name: p.name, Input: p.input, Invalid: p.invalid}}
	}
	return &fantasy.Part{Kind: p.kind, Text: p.text.String()}
}

// finishStream closes every part, then emits Finish (or the error that
// replaces it).
func (s *stream) finishStream() {
	if !s.started {
		s.fail(&fantasy.Error{Kind: fantasy.ErrTransient, API: API, Message: "empty response stream"})
		return
	}
	if !s.settle() {
		return
	}
	// The wire does not mark where a call ends, so a turn that ran out of
	// tokens was cut in the call written last, unless text or reasoning came
	// after it. The calls before it had ended.
	cut := -1
	if n := len(s.parts); n > 0 && s.parts[n-1].kind == fantasy.PartToolCall && mapFinish(s.finish) == fantasy.FinishLength {
		cut = s.tools.latest
	}
	invalid := 0
	for _, at := range s.tools.order {
		p := s.parts[at]
		p.input, p.invalid = normalizeToolInput(p.text.String(), at == cut)
		if p.invalid {
			invalid++
		}
	}
	finish, err := finishDecision(s.finish, len(s.tools.order), invalid)
	if err != nil {
		// Keep completed text for Collect, then report.
		if s.closeText() {
			s.fail(err)
		}
		return
	}
	if finish == fantasy.FinishStop && s.refused {
		finish = fantasy.FinishContentFilter // the wire says "stop" after a refusal
	}
	if !s.closeText() {
		return
	}
	for _, at := range s.tools.order {
		s.parts[at].done = true
	}
	if !s.flush() {
		return
	}
	ev := fantasy.Event{Kind: fantasy.EventFinish, Finish: finish}
	var trailer http.Header
	if s.trailer != nil {
		if t := s.trailer(); len(t) > 0 {
			trailer = t
		}
	}
	ev.Info = wire.FinishInfo(&s.fin, s.finish, "", trailer, s.extra, s.capture)
	s.emit(ev)
}

// finishDecision maps the last finish_reason given how many tool calls
// the stream had and how many of them have unparseable arguments.
func finishDecision(finish string, calls, invalid int) (fantasy.FinishReason, error) {
	complete := calls > 0 && invalid == 0
	if finish == "" {
		if complete {
			return fantasy.FinishToolCalls, nil // calls that all parse are a finished turn
		}
		return fantasy.FinishUnknown, &fantasy.Error{Kind: fantasy.ErrTransient, API: API, Message: "stream ended before a finish reason"}
	}
	r := mapFinish(finish)
	if r == fantasy.FinishStop && complete {
		r = fantasy.FinishToolCalls // Gemini says "stop" after tool calls
	}
	if r == fantasy.FinishToolCalls && calls == 0 {
		// The turn would end as if the model had asked for nothing. The
		// request is not at fault, and the usual cause is a gateway or
		// upstream dropping the tool-call deltas, so a retry may succeed:
		// transient, not invalid-request.
		return fantasy.FinishUnknown, &fantasy.Error{Kind: fantasy.ErrTransient, API: API, Message: "finish_reason tool_calls, but the stream carried no tool calls"}
	}
	return r, nil
}

// finishReasons maps finish_reason values, lowercased. A table, not a
// switch, to keep the binary small.
var finishReasons = [...]struct {
	name   string
	reason fantasy.FinishReason
}{
	{"stop", fantasy.FinishStop},
	{"end_turn", fantasy.FinishStop},
	{"stop_sequence", fantasy.FinishStop},
	{"eos", fantasy.FinishStop},
	{"length", fantasy.FinishLength},
	{"max_tokens", fantasy.FinishLength},
	{"model_length", fantasy.FinishLength},
	{"tool_calls", fantasy.FinishToolCalls},
	{"function_call", fantasy.FinishToolCalls},
	{"tool_use", fantasy.FinishToolCalls},
	{"content_filter", fantasy.FinishContentFilter},
	{"safety", fantasy.FinishContentFilter},
}

// mapFinish maps a finish_reason; unknown values give FinishUnknown.
func mapFinish(r string) fantasy.FinishReason {
	r = strings.ToLower(r)
	for _, f := range finishReasons {
		if f.name == r {
			return f.reason
		}
	}
	return fantasy.FinishUnknown
}

// mapUsage maps wire usage to fantasy usage. Some servers (xAI) count
// reasoning tokens outside completion_tokens; fold them in so OutputTokens
// always includes reasoning.
func mapUsage(u *Usage) fantasy.Usage {
	out := u.CompletionTokens
	rt := u.CompletionTokensDetails.ReasoningTokens
	if rt > 0 {
		disjoint := u.TotalTokens > 0 && u.PromptTokens+u.CompletionTokens+rt == u.TotalTokens
		if disjoint || rt > out {
			out += rt
		}
	}
	return fantasy.Usage{
		InputTokens:      u.PromptTokens,
		CacheReadTokens:  u.PromptTokensDetails.CachedTokens,
		CacheWriteTokens: u.PromptTokensDetails.CacheWriteTokens,
		OutputTokens:     out,
		ReasoningTokens:  rt,
		CostUSD:          u.Cost,
	}
}
