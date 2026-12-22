package chatcompletions

import (
	"context"
	"errors"
	"io"
	"strings"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonw"
	"charm.land/fantasy/v2/internal/servercodec"
	"charm.land/fantasy/v2/internal/wire"
	"charm.land/fantasy/v2/sse"
)

// StreamEncoder turns fantasy events into OpenAI chat.completion.chunk SSE.
// Pass every event to Event: EventStart writes the required initial
// assistant-role delta, once, EventUsage is held until EventFinish, and
// EventFinish or Fail ends the wire stream with data: [DONE]. From then on
// the stream is finished or failed: Event and Fail return an error without
// writing.
//
// EventKeepalive is written as an SSE comment once EventStart has written
// the initial role delta; before that it is dropped, so a pre-output
// keepalive cannot commit the response ahead of a failover.
//
// A rune split across two deltas of one part is held until that part's next
// delta completes it; each part holds its own, so interleaved parts never
// mix their runes. When a tool call's end brings its whole input, the input
// completes the rune and the held bytes are dropped. At any other boundary
// (the end of a text or reasoning part, or the finish) the held bytes go out as
// they are.
type StreamEncoder struct {
	opts    EncodeOptions
	sse     *sse.Writer
	id      string
	created int64
	model   string
	usage   fantasy.Usage
	// started marks the initial assistant-role delta written.
	started   bool
	nextTool  int
	truncated bool
	buf       []byte // reused for each chunk's JSON
	// state is the stream's terminal state, once EventFinish or Fail ended it.
	state servercodec.State
	// parts holds the state of each part the stream has written for, by
	// fantasy part index, in first-use order.
	parts map[int]*partState
	order []*partState
	// flush flushes the writer after every event, when it can report an
	// error; sse.Writer flushes a Flush()-style one itself.
	flush servercodec.Flusher
}

// partState is what the encoder keeps per part. A tool call's wire index is
// dense and independent of fantasy part indexes, so duplicate server IDs
// cannot merge two parallel calls.
type partState struct {
	kind fantasy.PartKind // the kind of its deltas; 0 until it has one
	// index is a tool call's wire index; started marks its opening delta
	// written; sent counts the argument bytes written, as the client
	// decodes them.
	index   int
	started bool
	sent    int
	// carry holds the leading bytes of a rune cut at the end of the part's
	// last delta, for its next delta to complete.
	carry servercodec.Carry
}

// NewStreamEncoder returns a server-side SSE encoder writing to w.
func NewStreamEncoder(w io.Writer, opts EncodeOptions) *StreamEncoder {
	e := &StreamEncoder{opts: opts, id: opts.ID, model: opts.Model, created: serverCreated(opts.Created), sse: sse.NewWriter(w), parts: make(map[int]*partState), buf: make([]byte, 0, 256), flush: servercodec.NewFlusher(w)}
	e.id = servercodec.NewID("chatcmpl-", e.id, false)
	return e
}

// part returns the state of part index, recorded on first use.
func (e *StreamEncoder) part(index int) *partState {
	p := e.parts[index]
	if p == nil {
		p = &partState{}
		e.parts[index] = p
		e.order = append(e.order, p)
	}
	return p
}

// start writes the required initial assistant-role delta, the first time
// only: a second one would repeat the role mid-stream.
func (e *StreamEncoder) start(info *fantasy.ResponseInfo) error {
	if e.opts.ID == "" && info.ID != "" {
		e.id = info.ID
	}
	if e.opts.Model == "" {
		e.model = info.Model
	}
	if e.started {
		return nil
	}
	e.started = true
	return e.chunk(&serverChunk{id: e.id, created: e.created, model: e.model, delta: &Delta{Role: RoleAssistant}})
}

// Event writes one fantasy event: a delta, a tool call's opening, the
// stream's start or its finish. Usage is recorded for the finish. Part
// boundaries and events with no OpenAI representation do not otherwise
// produce empty chunks.
func (e *StreamEncoder) Event(ev fantasy.Event) error {
	if err := e.state.Err(API); err != nil {
		return err
	}
	switch ev.Kind {
	case fantasy.EventTextDelta:
		return e.textDelta(fantasy.PartText, ev.Index, ev.Delta)
	case fantasy.EventReasoningDelta:
		return e.textDelta(fantasy.PartReasoning, ev.Index, ev.Delta)
	case fantasy.EventToolInputDelta:
		p := e.parts[ev.Index]
		if p == nil || !p.started {
			return invalid("events", "tool input delta before its tool call start")
		}
		return e.textDelta(fantasy.PartToolCall, ev.Index, ev.Delta)
	}
	switch ev.Kind {
	case fantasy.EventStart:
		if ev.Info == nil {
			return invalid("events", "start event has no response info")
		}
		return e.start(ev.Info)
	case fantasy.EventPartStart:
		if ev.Part != nil && ev.Part.Kind == fantasy.PartToolCall {
			return e.openTool(ev.Index, ev.Part.ToolCall, false)
		}
	case fantasy.EventPartEnd:
		if ev.Part == nil {
			return nil
		}
		switch ev.Part.Kind {
		case fantasy.PartToolCall:
			tc := ev.Part.ToolCall
			if tc == nil {
				return invalid("events", "tool call part has no tool call")
			}
			p := e.part(ev.Index)
			if tc.Invalid {
				e.truncated = true
			}
			if !p.started {
				return e.openTool(ev.Index, tc, true)
			}
			return e.flushToolArguments(p, tc)
		case fantasy.PartText, fantasy.PartReasoning:
			// The part is over: a rune it still holds cannot be completed.
			return e.flushHeld(e.parts[ev.Index])
		}
	case fantasy.EventUsage:
		if ev.Usage != nil {
			e.usage = e.usage.Merge(*ev.Usage)
		}
	case fantasy.EventKeepalive:
		if !e.started {
			return nil
		}
		return e.write(e.sse.Comment("keepalive"))
	case fantasy.EventFinish:
		return e.finish(ev)
	}
	return nil
}

// textDelta streams delta of kind from part. A rune cut at the end of the
// delta is held on the part for its next delta to complete, so it is not
// replaced on the wire by U+FFFD.
func (e *StreamEncoder) textDelta(kind fantasy.PartKind, part int, delta string) error {
	p := e.part(part)
	head := p.carry.Push(delta)
	if head == "" {
		return nil
	}
	p.kind = kind
	if kind == fantasy.PartToolCall {
		return e.emitToolArgument(p, head)
	}
	return e.emitText(kind == fantasy.PartReasoning, head)
}

// flushHeld writes a part's held rune tail as it is: the part ended before
// the rest of the rune arrived, and the delta it came from would have
// written it.
func (e *StreamEncoder) flushHeld(p *partState) error {
	if p == nil {
		return nil
	}
	held := p.carry.Held()
	if held == "" {
		return nil
	}
	if p.kind == fantasy.PartToolCall {
		return e.emitToolArgument(p, held)
	}
	return e.emitText(p.kind == fantasy.PartReasoning, held)
}

func (e *StreamEncoder) emitText(reasoning bool, s string) error {
	d := &Delta{Content: s}
	if reasoning {
		d = &Delta{ReasoningContent: s}
	}
	return e.chunk(&serverChunk{id: e.id, created: e.created, model: e.model, delta: d})
}

func (e *StreamEncoder) openTool(part int, call *fantasy.ToolCall, arguments bool) error {
	if call == nil {
		return invalid("events", "tool call part has no tool call")
	}
	p := e.part(part)
	if p.kind != fantasy.PartToolCall {
		p.kind, p.index = fantasy.PartToolCall, e.nextTool
		e.nextTool++
	}
	wire := ToolCall{Index: &p.index, ID: call.ID, Type: "function", Function: FunctionCall{Name: call.Name}}
	if arguments {
		// The part's end opens the call whole: its arguments are all there is.
		wire.Function.Arguments = servercodec.ValidUTF8(wireArguments(call))
		p.sent = len(wire.Function.Arguments)
		if call.Invalid {
			e.truncated = true
		}
	}
	p.started = true
	return e.chunk(&serverChunk{id: e.id, created: e.created, model: e.model, delta: &Delta{ToolCalls: []ToolCall{wire}}})
}

func (e *StreamEncoder) emitToolArgument(p *partState, argument string) error {
	argument = servercodec.ValidUTF8(argument)
	wire := ToolCall{Index: &p.index, Function: FunctionCall{Arguments: argument}}
	if err := e.chunk(&serverChunk{id: e.id, created: e.created, model: e.model, delta: &Delta{ToolCalls: []ToolCall{wire}}}); err != nil {
		return err
	}
	p.sent += len(argument)
	return nil
}

// flushToolArguments emits the part of call's arguments not already streamed
// as deltas, e.g. when PartEnd carries the whole input. The complete input
// supplies the rest of a carried rune, so the held bytes are dropped rather
// than written as a replacement and then again ahead of it; when it does not,
// they go out as they are.
func (e *StreamEncoder) flushToolArguments(p *partState, call *fantasy.ToolCall) error {
	full := servercodec.ValidUTF8(wireArguments(call))
	if held := p.carry.Complete(full, p.sent); held != "" {
		if err := e.emitToolArgument(p, held); err != nil {
			return err
		}
	}
	if p.sent < len(full) {
		return e.emitToolArgument(p, full[p.sent:])
	}
	return nil
}

// finish writes the finish chunk, the usage where EncodeOptions.Usage puts
// it, and [DONE]. A truncated Invalid tool call always forces
// finish_reason:length so the receiver retains its partial arguments
// instead of trying to run them.
func (e *StreamEncoder) finish(ev fantasy.Event) error {
	total := e.usage
	if ev.Usage != nil {
		total = total.Merge(*ev.Usage)
	}
	var usage *Usage
	if e.opts.Usage != UsageOmit {
		// Encoded once ahead: a usage that cannot be (an invalid UsageExtra
		// value) is refused while the stream is still open for Fail, not
		// after the finish chunk, which would leave it without its [DONE].
		u := e.opts.usage(total)
		en := enc{Enc: jsonw.Enc{B: e.buf[:0]}}
		if en.serverUsage(&u); en.Err != nil {
			return en.Err
		}
		usage = &u
	}
	e.state = servercodec.Finished // sticky from here: a write that fails is not retried
	for _, p := range e.order {
		if err := e.flushHeld(p); err != nil {
			return err
		}
	}
	finish := serverFinish(ev.Finish)
	if e.truncated {
		finish = "length"
	}
	last := &serverChunk{id: e.id, created: e.created, model: e.model, delta: &Delta{}, finish: finish, hasFinish: true}
	if e.opts.Usage == UsageOnFinish {
		last.usage = usage
	}
	if err := e.chunk(last); err != nil {
		return err
	}
	if e.opts.Usage == UsageTrailing {
		if err := e.chunk(&serverChunk{id: e.id, created: e.created, model: e.model, usage: usage, noChoices: true}); err != nil {
			return err
		}
	}
	return e.done()
}

// Fail writes an OpenAI error object in a chunk and then [DONE]. It does not
// write a finish chunk, so a fantasy client sees the error as stream-ending.
// Held rune tails are dropped with the output they belonged to.
func (e *StreamEncoder) Fail(err error) error {
	if ended := e.state.Err(API); ended != nil {
		return ended
	}
	e.state = servercodec.Failed
	body, _ := serverError(err)
	if err := e.chunk(&serverChunk{id: e.id, created: e.created, model: e.model, noChoices: true, failure: &body}); err != nil {
		return err
	}
	return e.done()
}

// Flush flushes the underlying writer when it supports either Flush() or
// Flush() error. sse.Writer already flushes a Flush()-style writer after each
// event; calling Flush explicitly is safe for buffered adapters.
func (e *StreamEncoder) Flush() error { return e.wrote(e.flush.Flush()) }

func (e *StreamEncoder) done() error { return e.write(e.sse.Event("", []byte("[DONE]"))) }

func (e *StreamEncoder) chunk(c *serverChunk) error {
	e.buf = e.buf[:0]
	en := enc{Enc: jsonw.Enc{B: e.buf}}
	en.serverChunk(c)
	if en.Err != nil {
		e.buf = en.B[:0]
		return en.Err
	}
	err := e.write(e.sse.Event("", en.B))
	e.buf = en.B[:0]
	return err
}

// write finishes an event the sse.Writer wrote with err. It handles Flush();
// the error-returning variant is ours to flush after every event as well.
func (e *StreamEncoder) write(err error) error {
	if err == nil {
		err = e.flush.AfterEvent()
	}
	return e.wrote(err)
}

// wrote records a failed write or flush as a failed stream: part of a frame
// may be out, and a later event would be appended to it.
func (e *StreamEncoder) wrote(err error) error {
	if err != nil {
		e.state = servercodec.Failed
	}
	return err
}

type serverChunk struct {
	id, model string
	created   int64
	delta     *Delta
	finish    string
	hasFinish bool
	noChoices bool
	usage     *Usage
	failure   *ErrorBody
}

func (e *enc) serverChunk(c *serverChunk) {
	o := e.Object(nil)
	o.StrAlways("id", c.id)
	o.Str("object", "chat.completion.chunk")
	o.Int("created", c.created)
	o.Str("model", c.model)
	if o.Name("choices") {
		if c.noChoices {
			e.B = append(e.B, '[', ']')
		} else {
			e.List(1, func(int) {
				co := e.Object(nil)
				co.Int("index", 0)
				if co.Name("delta") {
					if c.delta == nil {
						e.B = append(e.B, '{', '}')
					} else {
						e.serverDelta(c.delta)
					}
				}
				if c.hasFinish && co.Name("finish_reason") {
					if c.finish == "" {
						e.B = append(e.B, "null"...)
					} else {
						e.B = jsonw.AppendQuote(e.B, c.finish)
					}
				}
				co.End()
			})
		}
	}
	if c.usage != nil && o.Name("usage") {
		e.serverUsage(c.usage)
	}
	if c.failure != nil && o.Name("error") {
		e.serverError(*c.failure)
	}
	o.End()
}

func (e *enc) serverDelta(d *Delta) {
	o := e.Object(nil)
	o.Str("role", d.Role)
	o.Str("content", d.Content)
	o.Str("reasoning_content", d.ReasoningContent)
	if len(d.ToolCalls) > 0 && o.Name("tool_calls") {
		e.List(len(d.ToolCalls), func(i int) { e.toolCall(&d.ToolCalls[i]) })
	}
	o.End()
}

func serverFinish(reason fantasy.FinishReason) string {
	switch reason {
	case fantasy.FinishStop:
		return "stop"
	case fantasy.FinishLength:
		return "length"
	case fantasy.FinishToolCalls:
		return "tool_calls"
	case fantasy.FinishContentFilter:
		return "content_filter"
	default:
		return ""
	}
}

func serverUsage(u fantasy.Usage) Usage {
	return Usage{
		PromptTokens:     u.InputTokens,
		CompletionTokens: u.OutputTokens,
		TotalTokens:      u.InputTokens + u.OutputTokens,
		PromptTokensDetails: PromptTokensDetails{
			CachedTokens:     u.CacheReadTokens,
			CacheWriteTokens: u.CacheWriteTokens,
		},
		CompletionTokensDetails: CompletionTokensDetails{ReasoningTokens: u.ReasoningTokens},
		Cost:                    u.CostUSD,
	}
}

func (e *enc) serverUsage(u *Usage) {
	o := e.Object(u.Extra)
	o.Int("prompt_tokens", u.PromptTokens)
	o.Int("completion_tokens", u.CompletionTokens)
	o.Int("total_tokens", u.TotalTokens)
	if u.PromptTokensDetails != (PromptTokensDetails{}) && o.Name("prompt_tokens_details") {
		po := e.Object(nil)
		po.OptInt("cached_tokens", u.PromptTokensDetails.CachedTokens)
		po.OptInt("cache_write_tokens", u.PromptTokensDetails.CacheWriteTokens)
		po.OptInt("audio_tokens", u.PromptTokensDetails.AudioTokens)
		po.End()
	}
	if u.CompletionTokensDetails != (CompletionTokensDetails{}) && o.Name("completion_tokens_details") {
		co := e.Object(nil)
		co.OptInt("reasoning_tokens", u.CompletionTokensDetails.ReasoningTokens)
		co.OptInt("audio_tokens", u.CompletionTokensDetails.AudioTokens)
		co.OptInt("accepted_prediction_tokens", u.CompletionTokensDetails.AcceptedPredictionTokens)
		co.OptInt("rejected_prediction_tokens", u.CompletionTokensDetails.RejectedPredictionTokens)
		co.End()
	}
	if u.Cost != 0 {
		cost := u.Cost
		o.Float("cost", &cost)
	}
	o.End()
}

func serverError(err error) (ErrorBody, int) {
	kind := fantasy.KindOf(err)
	body := ErrorBody{Message: "internal server error"}
	if err != nil {
		body.Message = ""
		// A code or param of any other kind may name the upstream too.
		if fe := wire.OuterError(err); wire.Public(kind, fe) {
			body.Message, body.Code, body.Param = fe.Message, fe.Code, fe.Param
		}
	}
	status := 500
	body.Type = "server_error"
	switch kind {
	case fantasy.ErrAuth:
		status, body.Type = 401, "authentication_error"
	case fantasy.ErrRateLimit:
		status, body.Type = 429, "rate_limit_exceeded"
	case fantasy.ErrQuota:
		status, body.Type = 429, "insufficient_quota"
	case fantasy.ErrOverloaded:
		status, body.Type = 503, "overloaded_error"
	case fantasy.ErrTransient:
		status, body.Type = 500, "server_error"
	case fantasy.ErrContextOverflow:
		status, body.Type = 400, "context_length_exceeded"
	case fantasy.ErrInvalidRequest:
		status, body.Type = 400, "invalid_request_error"
	case fantasy.ErrNotFound:
		status, body.Type = 404, "not_found_error"
	case fantasy.ErrContentFilter:
		status, body.Type = 400, "content_filter"
	case fantasy.ErrReasoningRejected:
		status, body.Type = 400, "reasoning_rejected"
	case fantasy.ErrCanceled:
		status, body.Type = 499, "canceled"
	}
	deadline := errors.Is(err, context.DeadlineExceeded)
	if deadline {
		status, body.Type = 504, "server_error"
	}
	if body.Code == "" {
		body.Code = body.Type
	}
	if body.Message == "" {
		// Internal error strings (dial addresses, URLs with credentials,
		// causes) must not reach the client, and neither must the messages
		// wire.PublicMessage holds back.
		if deadline || kind == fantasy.ErrUnknown || kind == fantasy.ErrTransient {
			body.Message = "upstream request failed"
		} else {
			body.Message = strings.ReplaceAll(body.Type, "_", " ")
		}
	}
	return body, status
}

func (e *enc) serverError(body ErrorBody) {
	o := e.Object(nil)
	o.StrAlways("message", body.Message)
	o.Str("type", body.Type)
	o.Str("code", body.Code)
	o.Str("param", body.Param)
	o.End()
}
