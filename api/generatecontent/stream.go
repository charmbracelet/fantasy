package generatecontent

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
	"charm.land/fantasy/v2/transport"
)

// finishReason maps a finishReason. Tool calls are decided by the stream:
// Gemini finishes a function-call turn with STOP.
func finishReason(reason string) fantasy.FinishReason {
	switch reason {
	case FinishStop:
		return fantasy.FinishStop
	case FinishMaxTokens:
		return fantasy.FinishLength
	case FinishSafety, FinishRecitation, FinishBlocklist, FinishProhibitedContent, FinishSPII,
		FinishImageSafety, FinishImageProhibitedContent, FinishImageRecitation:
		return fantasy.FinishContentFilter
	}
	return fantasy.FinishUnknown
}

// mapUsage maps usage metadata. Output includes thoughts: candidates
// already counts them on some surfaces (older AI Studio, flipped by
// preview models) and not on others (Vertex, current AI Studio), so the
// total decides, defaulting to the documented disjoint sum.
func mapUsage(u *UsageMetadata) fantasy.Usage {
	in := u.PromptTokenCount + u.ToolUsePromptTokenCount
	out := u.CandidatesTokenCount
	if u.ThoughtsTokenCount > 0 && in+out != u.TotalTokenCount {
		out += u.ThoughtsTokenCount
	}
	return fantasy.Usage{
		InputTokens:     in,
		CacheReadTokens: u.CachedContentTokenCount,
		OutputTokens:    out,
		ReasoningTokens: u.ThoughtsTokenCount,
	}
}

// stream turns response chunks into fantasy events. Gemini sends whole
// parts; consecutive text (or thought) parts are one fantasy part, cut
// where a signature arrives so each goes back on its own wire part.
type stream struct {
	// fin is the Info of EventFinish, a field so finishing does not
	// allocate.
	fin    fantasy.ResponseInfo
	model  string
	header http.Header
	resp   *http.Response

	started  bool
	producer string
	capture  bool                      // Request.CaptureExtra; off costs nothing
	extra    map[string]jsontext.Value // bounded response-level members so far
	nparts   int

	open int // index of the open text or reasoning part; -1 for none
	kind fantasy.PartKind
	text []string
	sig  []byte // signature of the open reasoning part
	// sealed means the open text part came with a signature, so the next
	// text chunk starts a new part instead of merging into a signed one.
	sealed bool
	// held is the latest function call, emitted once the next part or the
	// finish reason shows whether MAX_TOKENS cut it off.
	held   *fantasy.ToolCall
	calls  bool
	ncalls int // calls given a made-up ID

	finish    string
	finishMsg string // the finishMessage that came with finish
	usage     []byte // the latest usageMetadata
	usageDec  usageDecoder
	usageErr  error         // why usage does not parse, reported at the end
	reported  fantasy.Usage // the last EventUsage
	err       error
}

func newStream(model string, resp *http.Response, capture bool) *stream {
	s := &stream{model: model, open: -1, resp: resp, capture: capture}
	if resp != nil {
		s.header = resp.Header
	}
	return s
}

// chunk processes one response and reports whether to keep going.
func (s *stream) chunk(r *Response, yield func(fantasy.Event, error) bool) bool {
	if r.Error != nil {
		s.err = statusFromBody(r.Error)
		return false
	}
	if b := r.PromptFeedback.BlockReason; b != "" {
		s.err = &fantasy.Error{Kind: fantasy.ErrContentFilter, API: API, Code: b,
			Message: cmp.Or(r.PromptFeedback.BlockReasonMessage, "prompt blocked: "+b)}
		return false
	}
	if s.capture {
		jsonr.MergeInfo(&s.extra, r.infoExtra, true)
	}
	if !s.start(r, yield) {
		return false
	}
	if !s.noteUsage(r, yield) {
		return false
	}
	if len(r.Candidates) == 0 {
		return true
	}
	c := &r.Candidates[0] // the client asks for one candidate
	for i := range c.Content.Parts {
		if !s.part(&c.Content.Parts[i], yield) {
			return false
		}
	}
	if c.FinishReason != "" {
		s.finish = c.FinishReason
		s.finishMsg = c.FinishMessage
	}
	return true
}

// noteUsage reports r's usage as it arrives, so that a stream that fails
// midway has said what it cost so far. The counts are cumulative: each event
// holds the totals to date, and unchanged ones are not repeated. Usage that
// does not parse fails the stream only when it ends, after its content.
func (s *stream) noteUsage(r *Response, yield func(fantasy.Event, error) bool) bool {
	um := r.UsageMetadata
	if len(r.usageRaw) > 0 {
		if bytes.Equal(r.usageRaw, s.usage) {
			return true
		}
		s.usage = append(s.usage[:0], r.usageRaw...)
		if s.usageErr = s.usageDec.parse(s.usage); s.usageErr != nil {
			return true
		}
		um = s.usageDec.u
	}
	u := mapUsage(&um)
	if u == (fantasy.Usage{}) || u == s.reported {
		return true
	}
	s.reported = u
	return yield(fantasy.Event{Kind: fantasy.EventUsage, Usage: &u}, nil)
}

// start emits EventStart once. Producer uses the requested model so replay
// matches aliases; the served model goes in Info.Model.
func (s *stream) start(r *Response, yield func(fantasy.Event, error) bool) bool {
	if s.started {
		return true
	}
	s.started = true
	model := cmp.Or(r.ModelVersion, s.model)
	s.producer = fantasy.ProducerOf(API, cmp.Or(s.model, model))
	var extra map[string]jsontext.Value
	if s.capture {
		extra = jsonr.CloneInfo(s.extra)
	}
	return yield(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: r.ResponseID, Model: model, Header: s.header, Extra: extra}}, nil)
}

func (s *stream) part(p *Part, yield func(fantasy.Event, error) bool) bool {
	if !s.release(false, yield) {
		return false
	}
	sig := p.ThoughtSignature
	if !p.isText() {
		if !s.close(yield) {
			return false
		}
		if p.InlineData == nil && p.FileData == nil && p.FunctionCall == nil {
			return s.provider(p, yield) // the signature stays inside its data
		}
		if len(sig) > 0 && !s.signature(sig, yield) {
			return false
		}
		switch {
		case p.FunctionCall != nil:
			return s.call(p.FunctionCall, yield)
		case p.InlineData != nil:
			return s.whole(&fantasy.Part{Kind: fantasy.PartFile, File: &fantasy.File{MediaType: p.InlineData.MimeType, Data: p.InlineData.Data}}, yield)
		default:
			return s.whole(&fantasy.Part{Kind: fantasy.PartFile, File: &fantasy.File{MediaType: p.FileData.MimeType, URL: p.FileData.FileURI}}, yield)
		}
	}
	if p.Thought {
		if p.Text == "" && len(sig) == 0 {
			return true
		}
		// A signed thought is its own part, so it replays unmerged.
		if (len(sig) > 0 || s.kind != fantasy.PartReasoning || s.open < 0) && !s.close(yield) {
			return false
		}
		if s.open < 0 && !s.openPart(fantasy.PartReasoning, yield) {
			return false
		}
		if p.Text != "" && !s.delta(p.Text, yield) {
			return false
		}
		if len(sig) == 0 {
			return true
		}
		s.sig = sig
		return s.close(yield)
	}
	if len(sig) > 0 && (!s.close(yield) || !s.signature(sig, yield)) {
		return false
	}
	if p.Text == "" {
		return true
	}
	if (s.sealed || s.kind != fantasy.PartText || s.open < 0) && (!s.close(yield) || !s.openPart(fantasy.PartText, yield)) {
		return false
	}
	s.sealed = len(sig) > 0
	return s.delta(p.Text, yield)
}

func (s *stream) openPart(kind fantasy.PartKind, yield func(fantasy.Event, error) bool) bool {
	s.open, s.kind = s.nparts, kind
	s.nparts++
	return yield(fantasy.Event{Kind: fantasy.EventPartStart, Index: s.open, Part: &fantasy.Part{Kind: kind}}, nil)
}

func (s *stream) delta(text string, yield func(fantasy.Event, error) bool) bool {
	s.text = append(s.text, text)
	ev := fantasy.Event{Kind: fantasy.EventTextDelta, Index: s.open, Delta: text}
	if s.kind == fantasy.PartReasoning {
		ev.Kind = fantasy.EventReasoningDelta
	}
	return yield(ev, nil)
}

// close ends the open text or reasoning part, if any.
func (s *stream) close(yield func(fantasy.Event, error) bool) bool {
	if s.open < 0 {
		return true
	}
	i := s.open
	s.open = -1
	p := &fantasy.Part{Kind: s.kind}
	var text string
	switch len(s.text) {
	case 0:
	case 1:
		text = s.text[0]
	default:
		text = strings.Join(s.text, "")
	}
	if s.kind == fantasy.PartText {
		p.Text = text
	} else {
		p.Reasoning = &fantasy.Reasoning{Text: text, Signature: s.sig, Producer: s.producer}
	}
	clear(s.text)
	s.text, s.sig, s.sealed = s.text[:0], nil, false
	return yield(fantasy.Event{Kind: fantasy.EventPartEnd, Index: i, Part: p}, nil)
}

// whole emits a part that arrives complete.
func (s *stream) whole(p *fantasy.Part, yield func(fantasy.Event, error) bool) bool {
	i := s.nparts
	s.nparts++
	start := &fantasy.Part{Kind: p.Kind}
	if p.ToolCall != nil {
		start.ToolCall = &fantasy.ToolCall{ID: p.ToolCall.ID, ItemID: p.ToolCall.ItemID, Name: p.ToolCall.Name}
	}
	if !yield(fantasy.Event{Kind: fantasy.EventPartStart, Index: i, Part: start}, nil) {
		return false
	}
	// The arguments as the model wrote them: an Invalid call's Input holds
	// them as a JSON string, which deltas are not.
	if p.ToolCall != nil && !yield(fantasy.Event{Kind: fantasy.EventToolInputDelta, Index: i, Delta: p.ToolCall.RawInput()}, nil) {
		return false
	}
	return yield(fantasy.Event{Kind: fantasy.EventPartEnd, Index: i, Part: p}, nil)
}

// signature emits a signature-only reasoning part for the part after it.
func (s *stream) signature(sig []byte, yield func(fantasy.Event, error) bool) bool {
	return s.whole(&fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Signature: sig, Producer: s.producer}}, yield)
}

// call emits a function call. Models before Gemini 3 send no ID, so one
// is made up to pair the result: call_<n> by position in the response,
// so recordings replay deterministically. Gemini ignores IDs it did not
// issue, and the agent keeps IDs unique across steps.
func (s *stream) call(f *FunctionCall, yield func(fantasy.Event, error) bool) bool {
	if f.Name == "" {
		s.err = &fantasy.Error{Kind: fantasy.ErrUnknown, API: API, Message: "function call without a name"}
		return false
	}
	s.calls = true
	tc := &fantasy.ToolCall{ID: f.ID, ItemID: f.ID, Name: f.Name, Input: f.Args}
	if tc.ID == "" {
		s.ncalls++
		tc.ID = "call_" + strconv.Itoa(s.ncalls)
	}
	if len(tc.Input) == 0 || tc.Input.Kind() == 'n' {
		tc.Input = jsontext.Value("{}")
	}
	s.held = tc
	return true
}

// release emits the held call. cut (a MAX_TOKENS finish) or arguments
// that are not an object make it Invalid, its input kept as a JSON
// string, so it is never run. A string is already the partial arguments
// as a JSON string (the shape a server answering in this format writes
// for a call that was cut off), so it is kept as it is.
func (s *stream) release(cut bool, yield func(fantasy.Event, error) bool) bool {
	tc := s.held
	if tc == nil {
		return true
	}
	s.held = nil
	if cut || tc.Input.Kind() != '{' || !tc.Input.IsValid() {
		wire.InvalidToolInput(tc)
	}
	return s.whole(&fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: tc}, yield)
}

// provider emits a part this package does not model (executableCode,
// codeExecutionResult, ...), to be replayed verbatim.
func (s *stream) provider(p *Part, yield func(fantasy.Event, error) bool) bool {
	data, err := p.json()
	if err != nil {
		s.err = &fantasy.Error{Kind: fantasy.ErrUnknown, API: API, Message: "unencodable part", Cause: err}
		return false
	}
	typ := "part"
	for k := range p.Extra {
		if typ == "part" || k < typ {
			typ = k // the data member, normally the only one
		}
	}
	if p.FunctionResponse != nil {
		typ = "functionResponse"
	}
	return s.whole(&fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: s.producer, Type: typ, Data: data}}, yield)
}

// end closes the open part and emits finish, or the error that
// a missing or failing finish reason means.
func (s *stream) end(yield func(fantasy.Event, error) bool) {
	switch {
	case s.err != nil:
	case s.finish == "":
		s.err = &fantasy.Error{Kind: fantasy.ErrTransient, API: API, Message: "stream ended before a finish reason"}
	case s.finish == FinishMissingThoughtSignature:
		s.err = &fantasy.Error{Kind: fantasy.ErrReasoningRejected, API: API, Code: s.finish, Message: "the model rejected the request for a missing thought signature"}
	}
	if s.err != nil {
		yield(fantasy.Event{}, s.fail(s.err))
		return
	}
	if !s.close(yield) || !s.release(s.finish == FinishMaxTokens, yield) {
		return
	}
	if s.usageErr != nil {
		yield(fantasy.Event{}, s.fail(&fantasy.Error{Kind: fantasy.ErrUnknown, API: API, Message: "malformed usageMetadata", Body: clone(s.usage), Cause: s.usageErr}))
		return
	}
	f := finishReason(s.finish)
	if s.calls && f == fantasy.FinishStop {
		f = fantasy.FinishToolCalls
	}
	yield(fantasy.Event{Kind: fantasy.EventFinish, Finish: f, Info: s.finishInfo(s.finish, s.finishMsg)}, nil)
}

// run decodes src to the end, then finishes or reports what stopped it.
func (s *stream) run(src sse.Source, yield func(fantasy.Event, error) bool) {
	var (
		dec chunkDecoder
		r   Response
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
		if err := dec.decode(src.Data(), &r); err != nil {
			s.err = &fantasy.Error{Kind: fantasy.ErrUnknown, API: API, Message: "malformed stream chunk", Body: clone(src.Data()), Cause: err}
			break
		}
		if !s.chunk(&r, yield) {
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
		if err := src.Err(); err != nil {
			s.err = transport.NetError(API, err)
		}
	}
	s.end(yield)
}

// replay feeds whole responses (a generateContent reply, or the JSON
// array streamGenerateContent sends without alt=sse) through the same
// machinery as the stream.
func (s *stream) replay(rs []Response, yield func(fantasy.Event, error) bool) {
	for i := range rs {
		if !s.chunk(&rs[i], yield) {
			if s.err == nil {
				return
			}
			break
		}
	}
	s.end(yield)
}

func clone(b []byte) []byte { return append([]byte(nil), b...) }

// fail completes an error that ends the stream with the response's
// headers and request id, as status errors carry them.
func (s *stream) fail(err error) error { return wire.AnnotateError(err, s.header) }

// finishInfo returns the Info for EventFinish: the raw stop reason,
// finish message, trailers and bounded Extra, or nil when there is none.
func (s *stream) finishInfo(raw, msg string) *fantasy.ResponseInfo {
	return wire.FinishInfo(&s.fin, raw, msg, wire.Trailer(s.resp), s.extra, s.capture)
}
