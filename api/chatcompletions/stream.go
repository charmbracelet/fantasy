package chatcompletions

import (
	"bytes"
	"encoding/json/jsontext"
	"iter"
	"net/http"
	"strconv"
	"strings"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/sse"
)

// Events turns a chat-completions event stream into fantasy events
// following the stream contract. model names the requested model for the
// reasoning Producer; header is reported in EventStart.
func Events(src sse.Source, model string, header http.Header) iter.Seq2[fantasy.Event, error] {
	return func(yield func(fantasy.Event, error) bool) {
		s := newStream(model, header, yield)
		s.run(src, nil)
	}
}

type part struct {
	kind   fantasy.PartKind
	text   strings.Builder
	done   bool
	id     string
	name   string
	wireID string
	key    int64 // wire index, or a negative key for unindexed calls
}

type stream struct {
	producer string
	header   http.Header
	yield    func(fantasy.Event, error) bool

	dec     ChunkDecoder
	chunk   Chunk
	started bool
	stopped bool // the consumer broke out of the range

	parts     []*part
	ended     int // parts[:ended] have had PartEnd
	text      int // open text part, -1 if none
	reasoning int // open reasoning part, -1 if none
	tools     []int
	latest    int   // last tool part created or extended, -1 if none
	unindexed int64 // next key for calls without an index
	finish    string
	pending   []pendingID // ids from empty indexed openers
	trailer   func() http.Header
}

type pendingID struct {
	key int64
	id  string
}

func newStream(model string, header http.Header, yield func(fantasy.Event, error) bool) *stream {
	return &stream{
		producer:  API + ":" + model,
		header:    header,
		yield:     yield,
		text:      -1,
		reasoning: -1,
		latest:    -1,
		unindexed: -1,
	}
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

func (s *stream) fail(err error) {
	if !s.stopped {
		s.yield(fantasy.Event{}, err)
		s.stopped = true
	}
}

// run reads src to the end. trailer, when set, is read after the body.
func (s *stream) run(src sse.Source, trailer func() http.Header) {
	s.trailer = trailer
	for !s.stopped && src.Next() {
		data := bytes.TrimSpace(src.Data())
		if string(src.Event()) == "error" {
			s.fail(streamError(data))
			return
		}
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
		if !s.handle(&s.chunk) {
			return
		}
	}
	if s.stopped {
		return
	}
	if err := src.Err(); err != nil {
		s.fail(netError(err))
		return
	}
	s.finishStream()
}

func (s *stream) start(c *Chunk) bool {
	if s.started {
		return true
	}
	s.started = true
	return s.emit(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: c.ID, Model: c.Model, Header: s.header}})
}

func (s *stream) handle(c *Chunk) bool {
	if !s.start(c) {
		return false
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
		if t := d.Thinking(); t != "" && !s.appendText(fantasy.PartReasoning, t) {
			return false
		}
		if d.Content != "" && !s.appendText(fantasy.PartText, d.Content) {
			return false
		}
		if d.Refusal != "" && !s.appendText(fantasy.PartText, d.Refusal) {
			return false
		}
		for j := range d.ToolCalls {
			if !s.toolDelta(&d.ToolCalls[j]) {
				return false
			}
		}
	}
	if u := c.Usage; u != nil {
		if fu := convertUsage(u); fu != (fantasy.Usage{}) {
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
	s.parts[*open].text.WriteString(delta)
	return s.emit(fantasy.Event{Kind: ev, Index: *open, Delta: delta})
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

// toolDelta routes one tool-call fragment. Indexed fragments key on the
// index. Unindexed ones (Gemini's OpenAI endpoint sends each parallel call
// whole without an index) continue the call with the same server id, or the
// latest call when nameless, or else start a new call.
func (s *stream) toolDelta(tc *ToolCall) bool {
	at := -1
	if tc.Index != nil {
		key := int64(*tc.Index)
		for _, i := range s.tools {
			if s.parts[i].key == key {
				at = i
				break
			}
		}
		if at < 0 {
			return s.newTool(key, tc)
		}
	} else {
		if tc.ID != "" {
			for _, i := range s.tools {
				if s.parts[i].wireID == tc.ID {
					at = i
					break
				}
			}
		}
		if at < 0 && tc.Function.Name == "" {
			at = s.latest
		}
		if at < 0 {
			s.unindexed--
			return s.newTool(s.unindexed, tc)
		}
	}
	p := s.parts[at]
	if p.name == "" {
		p.name = tc.Function.Name
	}
	if a := tc.Function.Arguments; a != "" {
		s.latest = at
		p.text.WriteString(a)
		return s.emit(fantasy.Event{Kind: fantasy.EventToolInputDelta, Index: at, Delta: a})
	}
	return true
}

func (s *stream) newTool(key int64, tc *ToolCall) bool {
	// Ollama and others send empty openers; wait for a name or arguments,
	// but keep an id the opener carried.
	if tc.Function.Name == "" && tc.Function.Arguments == "" {
		if tc.ID != "" && tc.Index != nil {
			s.pending = append(s.pending, pendingID{key, tc.ID})
		}
		return true
	}
	if !s.closeText() {
		return false
	}
	id := tc.ID
	if id == "" {
		for _, p := range s.pending {
			if p.key == key {
				id = p.id
			}
		}
	}
	wireID := id
	if id == "" {
		id = "tool-call-" + strconv.Itoa(len(s.tools))
	}
	at := len(s.parts)
	p := &part{kind: fantasy.PartToolCall, id: id, name: tc.Function.Name, wireID: wireID, key: key}
	s.parts = append(s.parts, p)
	s.tools = append(s.tools, at)
	s.latest = at
	ev := fantasy.Event{Kind: fantasy.EventPartStart, Index: at, Part: &fantasy.Part{
		Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: id, Name: p.name},
	}}
	if !s.emit(ev) {
		return false
	}
	if a := tc.Function.Arguments; a != "" {
		p.text.WriteString(a)
		return s.emit(fantasy.Event{Kind: fantasy.EventToolInputDelta, Index: at, Delta: a})
	}
	return true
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
		return &fantasy.Part{Kind: p.kind, Reasoning: &fantasy.Reasoning{Text: p.text.String(), Producer: s.producer}}
	case fantasy.PartToolCall:
		return &fantasy.Part{Kind: p.kind, ToolCall: &fantasy.ToolCall{ID: p.id, Name: p.name, Input: toolInput(p.text.String())}}
	}
	return &fantasy.Part{Kind: p.kind, Text: p.text.String()}
}

// toolInput keeps Input valid JSON: empty arguments mean {}, and
// arguments that do not parse (truncated, malformed) are kept as a JSON
// string so nothing is lost and nothing dispatches them as an object.
func toolInput(args string) jsontext.Value {
	if strings.TrimSpace(args) == "" {
		return jsontext.Value("{}")
	}
	v := jsontext.Value(args)
	if v.IsValid() {
		return v
	}
	q, _ := jsontext.AppendQuote(nil, args)
	return q
}

func (s *stream) toolsValid() bool {
	for _, i := range s.tools {
		a := s.parts[i].text.String()
		if strings.TrimSpace(a) == "" || !jsontext.Value(a).IsValid() {
			return false
		}
	}
	return len(s.tools) > 0
}

func (s *stream) finishStream() {
	if !s.started {
		s.fail(&fantasy.Error{Kind: fantasy.ErrTransient, API: API, Message: "empty response stream"})
		return
	}
	finish, known := mapFinish(s.finish)
	valid := s.toolsValid()
	switch {
	case s.finish == "" && valid:
		// No finish_reason but every call parses: a tool-call turn.
		finish = fantasy.FinishToolCalls
	case s.finish == "":
		if s.closeText() {
			s.fail(&fantasy.Error{Kind: fantasy.ErrTransient, API: API, Message: "stream ended before a finish reason"})
		}
		return
	case finish == fantasy.FinishStop && valid:
		// Gemini and others say "stop" after tool calls.
		finish = fantasy.FinishToolCalls
	case !known:
		finish = fantasy.FinishUnknown
	}
	if !s.closeText() {
		return
	}
	for _, i := range s.tools {
		s.parts[i].done = true
	}
	if !s.flush() {
		return
	}
	ev := fantasy.Event{Kind: fantasy.EventFinish, Finish: finish}
	if s.trailer != nil {
		if t := s.trailer(); len(t) > 0 {
			ev.Info = &fantasy.ResponseInfo{Trailer: t}
		}
	}
	s.emit(ev)
}

// mapFinish maps a finish_reason; known is false for values it does not
// recognize.
func mapFinish(r string) (fantasy.FinishReason, bool) {
	switch strings.ToLower(r) {
	case "stop", "end_turn", "stop_sequence", "eos":
		return fantasy.FinishStop, true
	case "length", "max_tokens", "model_length":
		return fantasy.FinishLength, true
	case "tool_calls", "function_call", "tool_use":
		return fantasy.FinishToolCalls, true
	case "content_filter", "safety":
		return fantasy.FinishContentFilter, true
	}
	return fantasy.FinishUnknown, false
}

// convertUsage maps wire usage to fantasy usage. Some servers (xAI) count
// reasoning tokens outside completion_tokens; fold them in so OutputTokens
// always includes reasoning.
func convertUsage(u *Usage) fantasy.Usage {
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
	}
}
