package chatcompletions

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonw"
	"charm.land/fantasy/v2/sse"
)

// StreamEncoder turns fantasy events into OpenAI chat.completion.chunk SSE.
// Start must be called before output events, EventUsage is held until Finish,
// and Finish or Fail terminates the wire stream with data: [DONE]. After Fail
// the encoder is failed: later Start, Event, Finish and Fail calls return an
// error without writing anything.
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
	sent      map[int]int // argument bytes written per part, as the client decodes them
	nextTool  int
	truncated bool
	buf       []byte // reused for each chunk's JSON
	// pending holds a trailing incomplete UTF-8 sequence between deltas.
	pendingKind byte
	pendingPart int
	pending     []byte
	failed      bool
	flusher     interface{ Flush() }
	flushErr    interface{ Flush() error }
}

var errStreamFailed = errors.New("chatcompletions: stream already failed")

const (
	pendingText byte = iota + 1
	pendingReasoning
	pendingToolInput
)

// NewStreamEncoder returns a server-side SSE encoder. ID overrides both a
// generated ID and the later Start info ID. Usage appends the final usage
// chunk with choices:[] after the finish chunk.
func NewStreamEncoder(w io.Writer, opts StreamOptions) *StreamEncoder {
	e := &StreamEncoder{opts: opts, id: opts.ID, sse: sse.NewWriter(w), tools: make(map[int]int), started: make(map[int]bool), sent: make(map[int]int), buf: make([]byte, 0, 256)}
	e.flusher, _ = w.(interface{ Flush() })
	e.flushErr, _ = w.(interface{ Flush() error })
	if e.id == "" {
		e.id = newServerID("")
	}
	return e
}

// Start writes the required initial assistant-role delta.
func (e *StreamEncoder) Start(info fantasy.ResponseInfo) error {
	if e.failed {
		return errStreamFailed
	}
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
	if e.failed {
		return errStreamFailed
	}
	switch ev.Kind {
	case fantasy.EventTextDelta:
		if ev.Delta != "" {
			return e.textDelta(false, ev.Index, ev.Delta)
		}
		return nil
	case fantasy.EventReasoningDelta:
		if ev.Delta != "" {
			return e.textDelta(true, ev.Index, ev.Delta)
		}
		return nil
	case fantasy.EventToolInputDelta:
		if _, ok := e.tools[ev.Index]; !ok {
			return invalid("events", "tool input delta before its tool call start")
		}
		if ev.Delta != "" {
			return e.toolArgument(ev.Index, ev.Delta)
		}
		return e.flushPending()
	}
	// A tool PartEnd can complete a carried partial rune from the call's
	// full input; leave its pending bytes for flushToolArguments.
	carryToolEnd := ev.Kind == fantasy.EventPartEnd && ev.Part != nil && ev.Part.Kind == fantasy.PartToolCall && ev.Part.ToolCall != nil && e.started[ev.Index] && e.pendingKind == pendingToolInput && e.pendingPart == ev.Index
	if !carryToolEnd {
		if err := e.flushPending(); err != nil {
			return err
		}
	}
	switch ev.Kind {
	case fantasy.EventStart:
		if ev.Info == nil {
			return invalid("events", "start event has no response info")
		}
		return e.Start(*ev.Info)
	case fantasy.EventPartStart:
		if ev.Part != nil && ev.Part.Kind == fantasy.PartToolCall {
			return e.openTool(ev.Index, ev.Part.ToolCall, false)
		}
	case fantasy.EventPartEnd:
		if ev.Part != nil && ev.Part.Kind == fantasy.PartToolCall && ev.Part.ToolCall != nil {
			tc := ev.Part.ToolCall
			if tc.Invalid {
				e.truncated = true
			}
			if !e.started[ev.Index] {
				return e.openTool(ev.Index, tc, true)
			}
			return e.flushToolArguments(ev.Index, tc)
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

// textDelta carries a partial UTF-8 sequence between consecutive deltas of
// the same part, so a rune split across chunks is not replaced by two
// U+FFFD.
func (e *StreamEncoder) textDelta(reasoning bool, part int, delta string) error {
	kind := pendingText
	if reasoning {
		kind = pendingReasoning
	}
	if e.pendingKind != 0 {
		if e.pendingKind == kind && e.pendingPart == part {
			delta = string(e.pending) + delta
		} else if err := e.flushPending(); err != nil {
			return err
		}
	}
	head, tail := splitUTF8Tail(delta)
	if tail != "" {
		e.pendingKind, e.pendingPart = kind, part
		e.pending = append(e.pending[:0], tail...)
	} else {
		e.pendingKind = 0
		e.pending = e.pending[:0]
	}
	if head == "" {
		return nil
	}
	return e.emitText(reasoning, head)
}

func (e *StreamEncoder) flushPending() error {
	if e.pendingKind == 0 {
		return nil
	}
	kind, part := e.pendingKind, e.pendingPart
	s := string(e.pending)
	e.pendingKind = 0
	e.pending = e.pending[:0]
	if kind == pendingToolInput {
		return e.emitToolArgument(part, s)
	}
	return e.emitText(kind == pendingReasoning, s)
}

func (e *StreamEncoder) emitText(reasoning bool, s string) error {
	d := &Delta{Content: s}
	if reasoning {
		d = &Delta{ReasoningContent: s}
	}
	return e.chunk(&serverChunk{id: e.id, model: e.model, delta: d})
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
		wire.Function.Arguments = validUTF8(wireArguments(call))
		e.sent[part] = len(wire.Function.Arguments)
		if call.Invalid {
			e.truncated = true
		}
	}
	e.started[part] = true
	return e.chunk(&serverChunk{id: e.id, model: e.model, delta: &Delta{ToolCalls: []ToolCall{wire}}})
}

// toolArgument carries a trailing partial UTF-8 sequence between argument
// deltas, as textDelta does, so a rune split across deltas is not replaced
// by U+FFFD on the wire.
func (e *StreamEncoder) toolArgument(part int, delta string) error {
	if e.pendingKind != 0 {
		if e.pendingKind == pendingToolInput && e.pendingPart == part {
			delta = string(e.pending) + delta
		} else if err := e.flushPending(); err != nil {
			return err
		}
	}
	head, tail := splitUTF8Tail(delta)
	if tail != "" {
		e.pendingKind, e.pendingPart = pendingToolInput, part
		e.pending = append(e.pending[:0], tail...)
	} else {
		e.pendingKind = 0
		e.pending = e.pending[:0]
	}
	if head == "" {
		return nil
	}
	return e.emitToolArgument(part, head)
}

func (e *StreamEncoder) emitToolArgument(part int, argument string) error {
	argument = validUTF8(argument)
	index := e.tools[part]
	wire := ToolCall{Index: &index, Function: FunctionCall{Arguments: argument}}
	if err := e.chunk(&serverChunk{id: e.id, model: e.model, delta: &Delta{ToolCalls: []ToolCall{wire}}}); err != nil {
		return err
	}
	e.sent[part] += len(argument)
	return nil
}

// validUTF8 replaces each invalid byte with U+FFFD the way jsonw quotes a
// string, so sent counts the bytes a client decodes rather than the raw
// input bytes a replacement expands or contracts.
func validUTF8(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	return string(appendValidUTF8(nil, []byte(s)))
}

// flushToolArguments emits the part of call's arguments not already streamed
// as deltas, e.g. when PartEnd carries the whole input.
func (e *StreamEncoder) flushToolArguments(part int, call *fantasy.ToolCall) error {
	full := validUTF8(wireArguments(call))
	if e.pendingKind == pendingToolInput && e.pendingPart == part && len(full) > e.sent[part] {
		// The complete input supplies the rest, including the completion of
		// a carried rune, so drop the partial bytes instead of emitting
		// them as replacements and then appending them again.
		e.pendingKind = 0
		e.pending = e.pending[:0]
	} else if err := e.flushPending(); err != nil {
		return err
	}
	if sent := e.sent[part]; len(full) > sent {
		return e.emitToolArgument(part, full[sent:])
	}
	return nil
}

// Finish writes the finish chunk, the optional usage chunk, and [DONE]. A
// truncated Invalid tool call always forces finish_reason:length so the
// receiver retains its partial arguments instead of trying to run them.
func (e *StreamEncoder) Finish(ev fantasy.Event) error {
	if e.failed {
		return errStreamFailed
	}
	if err := e.flushPending(); err != nil {
		return err
	}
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
// The failed state is sticky: later calls return errStreamFailed without
// writing after [DONE].
func (e *StreamEncoder) Fail(err error) error {
	if e.failed {
		return errStreamFailed
	}
	e.failed = true
	e.pendingKind = 0
	e.pending = e.pending[:0]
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
	if err != nil {
		body.Message = ""
		var fe *fantasy.Error
		if errors.As(err, &fe) && fe != nil {
			body.Message = fe.Message
			body.Code, body.Param = fe.Code, fe.Param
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
		// causes) must not reach the client; only the message on a
		// *fantasy.Error is provider text worth echoing.
		if deadline || kind == fantasy.ErrUnknown || kind == fantasy.ErrTransient {
			body.Message = "upstream request failed"
		} else {
			body.Message = strings.ReplaceAll(body.Type, "_", " ")
		}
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
