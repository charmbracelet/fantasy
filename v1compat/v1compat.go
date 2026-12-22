// Package v1compat runs a fantasy v2 Model behind the fantasy v1
// LanguageModel interface, so Crush can switch providers without touching
// its agent code. Only LanguageModel is bridged, never the v1 agent or its
// callbacks. It is a separate module: v2 never imports it or v1.
//
// Not bridged: v1 ProviderOptions (use WithPrepare to set v2 Reasoning
// and Options from the v1 Call); response provider metadata other
// than reasoning (logprobs; the id, headers and cost go to WithMetadata);
// penalties and ProviderDefinedTools (CallWarnings instead); system
// message position (all hoisted into Request.System); generated files in
// Stream (v1 has no such part); provider-executed v1 calls without a
// carrier (see reasoning.go). v2 Provider parts come out as
// provider-executed tool calls. Call ids a conversation already holds are
// replaced by UUIDs (see callID), and a v2 model that breaks the stream
// contract ends the stream with an Error part.
//
// Citations (v2.Part.Annotations) with a URL become v1 sources, following
// their text; Stream reports them once the text ends. A v1 source made here
// carries only the URL and title: the cited passage and its location are
// dropped, and so are annotations without a URL (of a document or file).
package v1compat

import (
	"cmp"
	"context"
	"net/http"
	"strconv"
	"time"

	v1 "charm.land/fantasy"
	"charm.land/fantasy/object"
	v2 "charm.land/fantasy/v2"
)

// Option configures LanguageModel.
type Option func(*lm)

// WithModel sets Request.Model and what Model() reports. v2 models carry
// no model id of their own, so most callers need it.
func WithModel(id string) Option { return func(l *lm) { l.model = id } }

// WithProvider sets what Provider() reports; the default is the wire API
// of the model (messages, chatcompletions, ...). v1 callers expect names
// like "anthropic" or "openai".
func WithProvider(name string) Option { return func(l *lm) { l.provider = name } }

// WithHeader sends a header with every request. Call.Headers override it.
func WithHeader(key, value string) Option {
	return func(l *lm) { l.header.Set(key, value) }
}

// WithPrepare edits each v2 request after conversion, with the v1 Call it
// came from: the place to set Reasoning and Options, since v1
// ProviderOptions are not bridged. Changing Request.Model also moves the
// reasoning rebuilt from v1 metadata to that model. The callback runs on
// every call, and calls may overlap, so it must be safe for concurrent use.
func WithPrepare(f func(*v2.Request, v1.Call)) Option { return func(l *lm) { l.prepare = f } }

// WithMetadata calls f after each response that finished, before v1 sees
// the Finish part or Generate returns, with what v1 has no place for: the
// response id and headers (Prism's model header), the raw finish reason,
// ResponseInfo.Extra and Usage.CostUSD. v1 requests cannot ask for Extra:
// set Request.CaptureExtra in WithPrepare to get it. Streams that fail do not call it. Calls may overlap, so
// f must be safe for concurrent use; to attribute a response to a request,
// carry the identity through the context in WithPrepare's closure.
func WithMetadata(f func(info v2.ResponseInfo, usage v2.Usage)) Option {
	return func(l *lm) { l.meta = f }
}

// LanguageModel returns m as a v1 fantasy.LanguageModel. It panics on a nil
// model, as a bug of the caller better found here than inside a stream.
func LanguageModel(m v2.Model, opts ...Option) v1.LanguageModel {
	if m == nil {
		panic("v1compat: LanguageModel called with a nil v2.Model")
	}
	l := &lm{m: m, provider: v2.Describe(m).API, header: http.Header{}}
	for _, o := range opts {
		o(l)
	}
	return l
}

type lm struct {
	m               v2.Model
	model, provider string
	header          http.Header
	prepare         func(*v2.Request, v1.Call)
	meta            func(v2.ResponseInfo, v2.Usage)
}

func (l *lm) Provider() string { return l.provider }
func (l *lm) Model() string    { return l.model }

// Objects use v1's tool-based path over Generate and Stream, as v1's providers do.
func (l *lm) GenerateObject(ctx context.Context, c v1.ObjectCall) (*v1.ObjectResponse, error) {
	return object.GenerateWithTool(ctx, l, c)
}

func (l *lm) StreamObject(ctx context.Context, c v1.ObjectCall) (v1.ObjectStreamResponse, error) {
	return object.StreamWithTool(ctx, l, c)
}

// broke is the error for a v2 model that breaks the stream contract.
func broke(what string) error {
	return &v1.Error{Title: "invalid provider response", Message: "v1compat: the v2 model broke the stream contract: " + what}
}

func (l *lm) Generate(ctx context.Context, call v1.Call) (*v1.Response, error) {
	req, warns, used, err := l.request(call)
	if err != nil {
		return nil, err
	}
	started := false
	resp, err := v2.Collect(func(yield func(v2.Event, error) bool) {
		for ev, err := range l.m.Stream(ctx, req) {
			started = started || err == nil && ev.Kind == v2.EventStart
			if !yield(ev, err) {
				return
			}
		}
	})
	if err != nil {
		return nil, mapErr(err, started)
	}
	parts := resp.Message.Parts
	ids := make([]string, len(parts))
	for i := range parts {
		if !valid(&parts[i]) {
			return nil, broke("a " + parts[i].Kind.String() + " part missing its payload")
		}
		ids[i] = callID(&parts[i], i, used)
	}
	out := &v1.Response{FinishReason: finishOut(resp.Finish), Usage: usageOut(resp.Usage), Warnings: warns, ProviderMetadata: v1.ProviderMetadata{}}
	for i := range parts {
		toolID := ""
		if sigOnly(&parts[i]) && i+1 < len(parts) && parts[i+1].Kind == v2.PartToolCall {
			toolID = ids[i+1]
		}
		if c, ok := contentOut(&parts[i], ids[i], toolID); ok {
			out.Content = append(out.Content, c)
		}
		for _, s := range sources(&parts[i]) {
			out.Content = append(out.Content, s)
		}
	}
	if l.meta != nil {
		l.meta(resp.Info, resp.Usage)
	}
	return out, nil
}

// contractBreak is the error ev makes of the stream contract, given how
// many parts have opened and whether EventStart already came; nil when it
// breaks nothing. A second EventStart is v1's incomplete-stream error
// rather than a broken contract: the response restarted after output, so
// v1 retries the step.
func contractBreak(ev v2.Event, open int, started bool) error {
	switch ev.Kind {
	case v2.EventStart:
		if started {
			return v1.NewIncompleteStreamError()
		}
	case v2.EventPartStart:
		switch {
		case ev.Part == nil:
			return broke("EventPartStart without a part")
		case ev.Index != open:
			return broke("part index " + strconv.Itoa(ev.Index) + " is not the next, " + strconv.Itoa(open))
		case ev.Part.Kind == v2.PartToolCall && ev.Part.ToolCall == nil, ev.Part.Kind == v2.PartProvider && ev.Part.Provider == nil:
			return broke("a started " + ev.Part.Kind.String() + " part without its id and name")
		}
	case v2.EventTextDelta, v2.EventReasoningDelta, v2.EventToolInputDelta, v2.EventPartEnd:
		switch {
		case ev.Index < 0 || ev.Index >= open:
			return broke("an event for part " + strconv.Itoa(ev.Index) + ", which was never started")
		case ev.Kind == v2.EventPartEnd && (ev.Part == nil || !valid(ev.Part)):
			return broke("EventPartEnd without a complete part")
		}
	case v2.EventUsage:
		if ev.Usage == nil {
			return broke("EventUsage without usage")
		}
	}
	return nil
}

// Stream emits StreamParts in v1's provider order: start/delta/end around
// each text, reasoning and tool input block, a ToolCall right after its
// ToolInputEnd, one Finish last, an Error part ending a failed stream.
// Block ids are part indexes; tool ids are call ids (see callID). A
// Gemini signature part waits for the call it precedes, so that its End
// can name it, as v1's Google provider does.
func (l *lm) Stream(ctx context.Context, call v1.Call) (v1.StreamResponse, error) {
	req, warns, used, err := l.request(call)
	if err != nil {
		return nil, err
	}
	return func(yield func(v1.StreamPart) bool) {
		var at time.Time
		send := func(p v1.StreamPart) bool { p.ReceivedAt = at; return yield(p) }
		if len(warns) > 0 && !send(v1.StreamPart{Type: v1.StreamPartTypeWarnings, Warnings: warns}) {
			return
		}
		var (
			ids     []string       // v1 id of each v2 part index
			acc     v2.Accumulator // of Info and Usage, merged as in Generate
			started bool
			pend    *v2.Part // signature part whose End waits for the next part
			pendID  string
		)
		fail := func(err error) { send(v1.StreamPart{Type: v1.StreamPartTypeError, Error: err}) }
		flush := func(toolID string) bool {
			p := pend
			pend = nil
			return send(v1.StreamPart{Type: v1.StreamPartTypeReasoningEnd, ID: pendID, ProviderMetadata: metaOut(p, toolID)})
		}
		for ev, err := range l.m.Stream(ctx, req) {
			if at.IsZero() {
				at = time.Now()
			}
			if err != nil {
				fail(mapErr(err, started))
				return
			}
			if err := contractBreak(ev, len(ids), started); err != nil {
				fail(err)
				return
			}
			// The v1 id of a part starting now; callID marks it used, so it is
			// made once per part.
			var startID string
			if ev.Kind == v2.EventPartStart {
				startID = callID(ev.Part, ev.Index, used)
			}
			// A signature part waits for the tool call it precedes, whose id
			// names its End; any other event but a keepalive or usage ends it
			// unnamed first.
			if pend != nil && ev.Kind != v2.EventKeepalive && ev.Kind != v2.EventUsage {
				toolID := ""
				if ev.Kind == v2.EventPartStart && ev.Part.Kind == v2.PartToolCall {
					toolID = startID
				}
				if !flush(toolID) {
					return
				}
			}
			ok := true
			switch ev.Kind {
			case v2.EventStart:
				started = true
				acc.Add(ev)
			case v2.EventPartStart:
				switch ev.Part.Kind {
				case v2.PartText:
					ok = send(v1.StreamPart{Type: v1.StreamPartTypeTextStart, ID: startID})
				case v2.PartReasoning:
					ok = send(v1.StreamPart{Type: v1.StreamPartTypeReasoningStart, ID: startID})
				case v2.PartToolCall:
					ok = send(v1.StreamPart{Type: v1.StreamPartTypeToolInputStart, ID: startID, ToolCallName: ev.Part.ToolCall.Name})
				}
				ids = append(ids, startID)
			case v2.EventTextDelta:
				ok = send(v1.StreamPart{Type: v1.StreamPartTypeTextDelta, ID: ids[ev.Index], Delta: ev.Delta})
			case v2.EventReasoningDelta:
				ok = send(v1.StreamPart{Type: v1.StreamPartTypeReasoningDelta, ID: ids[ev.Index], Delta: ev.Delta})
			case v2.EventToolInputDelta:
				ok = send(v1.StreamPart{Type: v1.StreamPartTypeToolInputDelta, ID: ids[ev.Index], Delta: ev.Delta})
			case v2.EventPartEnd:
				id, p := ids[ev.Index], ev.Part
				switch {
				case p.Kind == v2.PartText:
					ok = send(v1.StreamPart{Type: v1.StreamPartTypeTextEnd, ID: id})
					for _, s := range sources(p) {
						ok = ok && send(v1.StreamPart{Type: v1.StreamPartTypeSource, ID: s.ID, SourceType: s.SourceType, URL: s.URL, Title: s.Title})
					}
				case sigOnly(p):
					pend, pendID = p, id
				case p.Kind == v2.PartReasoning:
					ok = send(v1.StreamPart{Type: v1.StreamPartTypeReasoningEnd, ID: id, ProviderMetadata: metaOut(p, "")})
				case p.Kind == v2.PartToolCall:
					ok = send(v1.StreamPart{Type: v1.StreamPartTypeToolInputEnd, ID: id}) &&
						send(v1.StreamPart{Type: v1.StreamPartTypeToolCall, ID: id, ToolCallName: p.ToolCall.Name, ToolCallInput: p.ToolCall.RawInput()})
				case p.Kind == v2.PartProvider:
					ok = send(v1.StreamPart{Type: v1.StreamPartTypeToolCall, ID: id, ToolCallName: p.Provider.Type, ToolCallInput: string(p.Provider.Data), ProviderExecuted: true, ProviderMetadata: metaOut(p, "")})
				}
			case v2.EventUsage:
				acc.Add(ev)
			case v2.EventKeepalive:
				ok = send(v1.StreamPart{Type: v1.StreamPartTypeKeepalive})
			case v2.EventFinish:
				acc.Add(ev)
				resp := acc.Response()
				if l.meta != nil {
					l.meta(resp.Info, resp.Usage)
				}
				send(v1.StreamPart{Type: v1.StreamPartTypeFinish, ID: resp.Info.ID, FinishReason: finishOut(ev.Finish), Usage: usageOut(resp.Usage), ProviderMetadata: v1.ProviderMetadata{}})
				return
			}
			if !ok {
				return
			}
		}
		// A v2 model ends with Finish or an error; anything else is a cut stream.
		fail(cmp.Or(ctx.Err(), error(v1.NewIncompleteStreamError())))
	}, nil
}
