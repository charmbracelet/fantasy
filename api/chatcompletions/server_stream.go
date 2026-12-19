package chatcompletions

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"strconv"
	"strings"
	"time"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonw"
	"charm.land/fantasy/v2/sse"
)

// StreamEncoder turns fantasy events into OpenAI chat.completion.chunk SSE.
// Start must be called before output events, EventUsage is held until Finish,
// and Finish or Fail terminates the wire stream with data: [DONE].
type StreamEncoder struct {
	opts  StreamOptions
	sse   *sse.Writer
	id    string
	model string
	usage fantasy.Usage
	// Wire tool indexes are dense and independent of fantasy part indexes;
	// duplicate server IDs therefore cannot merge two parallel calls.
	tools     map[int]int
	started   map[int]bool
	nextTool  int
	truncated bool
	flusher   interface{ Flush() }
	flushErr  interface{ Flush() error }
}

// NewStreamEncoder returns a server-side SSE encoder. ID overrides both a
// generated ID and the later Start info ID. Usage appends the final usage
// chunk with choices:[] after the finish chunk.
func NewStreamEncoder(w io.Writer, opts StreamOptions) *StreamEncoder {
	e := &StreamEncoder{opts: opts, id: opts.ID, sse: sse.NewWriter(w), tools: make(map[int]int), started: make(map[int]bool)}
	e.flusher, _ = w.(interface{ Flush() })
	e.flushErr, _ = w.(interface{ Flush() error })
	if e.id == "" {
		e.id = newServerID("")
	}
	return e
}

// Start writes the required initial assistant-role delta.
func (e *StreamEncoder) Start(info fantasy.ResponseInfo) error {
	if e.opts.ID == "" && info.ID != "" {
		e.id = info.ID
	}
	e.model = info.Model
	return e.chunk(&serverChunk{id: e.id, model: e.model, delta: &Delta{Role: RoleAssistant}})
}

// Event writes a delta, opens a tool call, or records usage for Finish.
// Part boundaries and events with no OpenAI representation do not otherwise
// produce empty chunks.
func (e *StreamEncoder) Event(ev fantasy.Event) error {
	switch ev.Kind {
	case fantasy.EventStart:
		if ev.Info == nil {
			return invalid("events", "start event has no response info")
		}
		return e.Start(*ev.Info)
	case fantasy.EventTextDelta:
		if ev.Delta != "" {
			return e.chunk(&serverChunk{id: e.id, model: e.model, delta: &Delta{Content: ev.Delta}})
		}
	case fantasy.EventReasoningDelta:
		if ev.Delta != "" {
			return e.chunk(&serverChunk{id: e.id, model: e.model, delta: &Delta{ReasoningContent: ev.Delta}})
		}
	case fantasy.EventPartStart:
		if ev.Part != nil && ev.Part.Kind == fantasy.PartToolCall {
			return e.openTool(ev.Index, ev.Part.ToolCall, false)
		}
	case fantasy.EventToolInputDelta:
		if _, ok := e.tools[ev.Index]; !ok {
			return invalid("events", "tool input delta before its tool call start")
		}
		if ev.Delta != "" {
			return e.toolArgument(ev.Index, ev.Delta)
		}
	case fantasy.EventPartEnd:
		if ev.Part != nil && ev.Part.Kind == fantasy.PartToolCall && ev.Part.ToolCall != nil {
			if ev.Part.ToolCall.Invalid {
				e.truncated = true
			}
			if !e.started[ev.Index] {
				return e.openTool(ev.Index, ev.Part.ToolCall, true)
			}
		}
	case fantasy.EventUsage:
		if ev.Usage != nil {
			e.usage = e.usage.Merge(*ev.Usage)
		}
	case fantasy.EventKeepalive:
		return e.write(e.sse.Comment("keepalive"))
	case fantasy.EventFinish:
		return e.Finish(ev)
	}
	return nil
}

func (e *StreamEncoder) openTool(part int, call *fantasy.ToolCall, arguments bool) error {
	if call == nil {
		return invalid("events", "tool call part has no tool call")
	}
	index, ok := e.tools[part]
	if !ok {
		index = e.nextTool
		e.nextTool++
		e.tools[part] = index
	}
	wire := ToolCall{Index: &index, ID: call.ID, Type: "function", Function: FunctionCall{Name: call.Name}}
	if arguments {
		wire.Function.Arguments = wireArguments(call)
		if call.Invalid {
			e.truncated = true
		}
	}
	e.started[part] = true
	return e.chunk(&serverChunk{id: e.id, model: e.model, delta: &Delta{ToolCalls: []ToolCall{wire}}})
}

func (e *StreamEncoder) toolArgument(part int, argument string) error {
	index := e.tools[part]
	wire := ToolCall{Index: &index, Function: FunctionCall{Arguments: argument}}
	return e.chunk(&serverChunk{id: e.id, model: e.model, delta: &Delta{ToolCalls: []ToolCall{wire}}})
}

// Finish writes the finish chunk, the optional usage chunk, and [DONE]. A
// truncated Invalid tool call always forces finish_reason:length so the
// receiver retains its partial arguments instead of trying to run them.
func (e *StreamEncoder) Finish(ev fantasy.Event) error {
	finish := serverFinish(ev.Finish)
	if e.truncated {
		finish = "length"
	}
	if err := e.chunk(&serverChunk{id: e.id, model: e.model, delta: &Delta{}, finish: finish, hasFinish: true}); err != nil {
		return err
	}
	if ev.Usage != nil {
		e.usage = e.usage.Merge(*ev.Usage)
	}
	if e.opts.Usage {
		u := serverUsage(e.usage)
		if err := e.chunk(&serverChunk{id: e.id, model: e.model, usage: &u, noChoices: true}); err != nil {
			return err
		}
	}
	return e.done()
}

// Fail writes an OpenAI error object in a chunk and then [DONE]. It does not
// write a finish chunk, so a fantasy client sees the error as stream-ending.
func (e *StreamEncoder) Fail(err error) error {
	body, _, _ := serverError(err)
	if err := e.chunk(&serverChunk{id: e.id, model: e.model, noChoices: true, failure: &body}); err != nil {
		return err
	}
	return e.done()
}

// Flush flushes the underlying writer when it supports either Flush() or
// Flush() error. sse.Writer already flushes a Flush()-style writer after each
// event; calling Flush explicitly is safe for buffered adapters.
func (e *StreamEncoder) Flush() error {
	if e.flushErr != nil {
		return e.flushErr.Flush()
	}
	if e.flusher != nil {
		e.flusher.Flush()
	}
	return nil
}

func (e *StreamEncoder) done() error { return e.write(e.sse.Event("", []byte("[DONE]"))) }

func (e *StreamEncoder) chunk(c *serverChunk) error {
	en := enc{Enc: jsonw.Enc{B: make([]byte, 0, 256)}}
	en.serverChunk(c)
	if en.Err != nil {
		return en.Err
	}
	return e.write(e.sse.Event("", en.B))
}

func (e *StreamEncoder) write(err error) error {
	if err != nil {
		return err
	}
	// sse.Writer handles Flush(); the error-returning variant is ours to
	// flush after every event as well.
	if e.flushErr != nil {
		return e.flushErr.Flush()
	}
	return nil
}

type serverChunk struct {
	id, model string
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
	o := e.Object(nil)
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

func serverError(err error) (ErrorBody, int, error) {
	kind := fantasy.KindOf(err)
	body := ErrorBody{Message: "internal server error"}
	var fe *fantasy.Error
	if errors.As(err, &fe) {
		body.Message = fe.Message
		if body.Message == "" && fe.Cause != nil {
			body.Message = fe.Cause.Error()
		}
		body.Code, body.Param = fe.Code, fe.Param
	} else if err != nil {
		body.Message = err.Error()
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
	if body.Code == "" {
		body.Code = body.Type
	}
	if body.Message == "" {
		body.Message = strings.ReplaceAll(body.Type, "_", " ")
	}
	return body, status, nil
}

func (e *enc) serverError(body ErrorBody) {
	o := e.Object(nil)
	o.StrAlways("message", body.Message)
	o.Str("type", body.Type)
	o.Str("code", body.Code)
	o.Str("param", body.Param)
	o.End()
}

func newServerID(id string) string {
	if id != "" {
		return id
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err == nil {
		return "chatcmpl-" + hex.EncodeToString(b[:])
	}
	// Entropy failure is exceptionally rare; a timestamp is still a valid
	// OpenAI-shaped identifier and avoids making stream construction fallible.
	return "chatcmpl-" + strconv.FormatInt(time.Now().UnixNano(), 36)
}
