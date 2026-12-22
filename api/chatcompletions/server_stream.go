package chatcompletions

import (
	"context"
	"errors"
	"io"
	"math"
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
// mix their runes. A part's end writes what of its content was not streamed:
// that completes a held rune, and otherwise the held bytes go out as they
// are.
//
// An event that breaks the stream contract (servercodec.Contract), or that
// cannot be encoded, is refused, and the refusal is sticky: Event then
// returns that error without writing, and only Fail still writes.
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
	state    servercodec.State
	contract servercodec.Contract
	// parts holds the state of each part started, by fantasy part index.
	parts map[int]*partState
	// flush flushes the writer after every event, when it can report an
	// error; sse.Writer flushes a Flush()-style one itself.
	flush servercodec.Flusher
}

// partState is what the encoder keeps per part. A tool call's wire index is
// dense and independent of fantasy part indexes, so duplicate server IDs
// cannot merge two parallel calls.
type partState struct {
	kind  fantasy.PartKind
	index int // a tool call's wire index
	sent  int // text or argument bytes written, as the client decodes them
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

// Event writes one fantasy event: a delta, a tool call's opening, what a
// part's end adds, the stream's start or its finish. Usage is recorded for
// the finish. Parts and events with no OpenAI representation do not produce
// empty chunks.
func (e *StreamEncoder) Event(ev fantasy.Event) error {
	if err := e.contract.Check(API, e.state, &ev); err != nil {
		return err
	}
	err := e.event(&ev) // first: it may change e.state
	return e.contract.Latch(e.state, err)
}

func (e *StreamEncoder) event(ev *fantasy.Event) error {
	switch ev.Kind {
	case fantasy.EventTextDelta, fantasy.EventReasoningDelta, fantasy.EventToolInputDelta:
		p := e.parts[ev.Index]
		return e.emit(p, p.carry.Push(ev.Delta))
	case fantasy.EventStart:
		return e.start(ev.Info)
	case fantasy.EventPartStart:
		p := &partState{kind: ev.Part.Kind}
		e.parts[ev.Index] = p
		if p.kind == fantasy.PartToolCall {
			return e.openTool(p, ev.Part.ToolCall)
		}
	case fantasy.EventPartEnd:
		p := e.parts[ev.Index]
		switch p.kind {
		case fantasy.PartText:
			return e.complete(p, ev.Part.Text)
		case fantasy.PartReasoning:
			return e.complete(p, ev.Part.Reasoning.Text)
		case fantasy.PartToolCall:
			if ev.Part.ToolCall.Invalid {
				e.truncated = true
			}
			return e.complete(p, wireArguments(ev.Part.ToolCall))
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

// openTool writes a tool call's opening delta: its index, id and name.
func (e *StreamEncoder) openTool(p *partState, call *fantasy.ToolCall) error {
	p.index = e.nextTool
	e.nextTool++
	return e.toolChunk(ToolCall{Index: &p.index, ID: call.ID, Type: "function", Function: FunctionCall{Name: call.Name}})
}

func (e *StreamEncoder) toolChunk(call ToolCall) error {
	return e.chunk(&serverChunk{id: e.id, created: e.created, model: e.model, delta: &Delta{ToolCalls: []ToolCall{call}}})
}

// emit writes s, whole runes or held bytes going out as they are, as a delta
// of p. sent counts what the client decodes, so invalid bytes are replaced
// before they are counted.
func (e *StreamEncoder) emit(p *partState, s string) error {
	if s == "" {
		return nil
	}
	s = servercodec.ValidUTF8(s)
	p.sent += len(s)
	d := &Delta{}
	switch p.kind {
	case fantasy.PartToolCall:
		return e.toolChunk(ToolCall{Index: &p.index, Function: FunctionCall{Arguments: s}})
	case fantasy.PartReasoning:
		d.ReasoningContent = s
	default:
		d.Content = s
	}
	return e.chunk(&serverChunk{id: e.id, created: e.created, model: e.model, delta: d})
}

// complete writes the rest of full, the part's whole content at its end, past
// what its deltas carried. full supplies the rest of a held rune, so the held
// bytes are dropped rather than written as a replacement and then again ahead
// of it; when it does not, they go out as they are.
func (e *StreamEncoder) complete(p *partState, full string) error {
	full = servercodec.ValidUTF8(full)
	if err := e.emit(p, p.carry.Complete(full, p.sent)); err != nil {
		return err
	}
	return e.emit(p, full[min(p.sent, len(full)):])
}

// finish writes the finish chunk, the usage where EncodeOptions.Usage puts
// it, and [DONE]. A truncated Invalid tool call always forces
// finish_reason:length so the receiver retains its partial arguments
// instead of trying to run them.
func (e *StreamEncoder) finish(ev *fantasy.Event) error {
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
	finish := serverFinish(ev.Finish)
	if e.truncated {
		finish = "length"
	}
	last := &serverChunk{id: e.id, created: e.created, model: e.model, delta: &Delta{}, finish: finish}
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
	finish    string // finish_reason, on the finish chunk only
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
				co.Str("finish_reason", c.finish)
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

// serverFinish is the finish_reason for a finish. It is never empty: a client
// reads a null one as a stream that was cut short. OpenAI has no name for a
// finish it does not know, so "other" stands in, which reads back as
// FinishUnknown.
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
		return "other"
	}
}

// serverUsage is u on the wire. A cost JSON cannot hold (NaN or an
// infinity) is left out, rather than failing the reply it came with.
func serverUsage(u fantasy.Usage) Usage {
	if math.IsNaN(u.CostUSD) || math.IsInf(u.CostUSD, 0) {
		u.CostUSD = 0
	}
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
