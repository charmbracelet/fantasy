// Package v1compat runs a fantasy v2 Model behind the fantasy v1
// LanguageModel interface, so Crush can switch providers without touching
// its agent code. Only LanguageModel is bridged, never the v1 agent or its
// callbacks. It is a separate module: v2 never imports it or v1.
//
// Not bridged: v1 ProviderOptions (use WithPrepare to set v2 Reasoning,
// Options and Extra from the v1 Call); response provider metadata other
// than reasoning (logprobs, OpenRouter cost, header capture); penalties
// and ProviderDefinedTools (CallWarnings instead); system message
// position (all hoisted into Request.System); generated files in Stream
// (v1 has no such part); provider-executed v1 calls without a carrier
// (see reasoning.go). v2 Provider parts come out as provider-executed
// tool calls.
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
// came from: the place to set Reasoning, Options and Extra, since v1
// ProviderOptions are not bridged.
func WithPrepare(f func(*v2.Request, v1.Call)) Option { return func(l *lm) { l.prepare = f } }

// LanguageModel returns m as a v1 fantasy.LanguageModel.
func LanguageModel(m v2.Model, opts ...Option) v1.LanguageModel {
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

func (l *lm) Generate(ctx context.Context, call v1.Call) (*v1.Response, error) {
	req, warns, err := l.request(call)
	if err != nil {
		return nil, err
	}
	resp, err := v2.Generate(ctx, l.m, req)
	if err != nil {
		return nil, mapErr(err)
	}
	out := &v1.Response{FinishReason: finishOut(resp.Finish), Usage: usageOut(resp.Usage), Warnings: warns, ProviderMetadata: v1.ProviderMetadata{}}
	for i := range resp.Message.Parts {
		if c, ok := contentOut(&resp.Message.Parts[i], i); ok {
			out.Content = append(out.Content, c)
		}
	}
	return out, nil
}

// Stream emits StreamParts in v1's provider order: start/delta/end around
// each text, reasoning and tool input block, a ToolCall right after its
// ToolInputEnd, one Finish last, an Error part ending a failed stream.
// Block ids are part indexes; tool ids are call ids.
func (l *lm) Stream(ctx context.Context, call v1.Call) (v1.StreamResponse, error) {
	req, warns, err := l.request(call)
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
			ids   []string // v1 id of each v2 part index
			usage v2.Usage
			resp  v2.ResponseInfo
		)
		for ev, err := range l.m.Stream(ctx, req) {
			if at.IsZero() {
				at = time.Now()
			}
			if err != nil {
				send(v1.StreamPart{Type: v1.StreamPartTypeError, Error: mapErr(err)})
				return
			}
			ok := true
			switch ev.Kind {
			case v2.EventStart:
				if ev.Info != nil {
					resp = *ev.Info
				}
			case v2.EventPartStart:
				id := strconv.Itoa(ev.Index)
				switch p := ev.Part; p.Kind {
				case v2.PartText:
					ok = send(v1.StreamPart{Type: v1.StreamPartTypeTextStart, ID: id})
				case v2.PartReasoning:
					ok = send(v1.StreamPart{Type: v1.StreamPartTypeReasoningStart, ID: id})
				case v2.PartToolCall:
					id = p.ToolCall.ID
					ok = send(v1.StreamPart{Type: v1.StreamPartTypeToolInputStart, ID: id, ToolCallName: p.ToolCall.Name})
				}
				ids = append(ids, id)
			case v2.EventTextDelta:
				ok = send(v1.StreamPart{Type: v1.StreamPartTypeTextDelta, ID: ids[ev.Index], Delta: ev.Delta})
			case v2.EventReasoningDelta:
				ok = send(v1.StreamPart{Type: v1.StreamPartTypeReasoningDelta, ID: ids[ev.Index], Delta: ev.Delta})
			case v2.EventToolInputDelta:
				ok = send(v1.StreamPart{Type: v1.StreamPartTypeToolInputDelta, ID: ids[ev.Index], Delta: ev.Delta})
			case v2.EventPartEnd:
				ok = l.partEnd(send, ids[ev.Index], ev.Index, ev.Part)
			case v2.EventUsage:
				usage = usage.Merge(*ev.Usage)
			case v2.EventKeepalive:
				ok = send(v1.StreamPart{Type: v1.StreamPartTypeKeepalive})
			case v2.EventFinish:
				send(v1.StreamPart{Type: v1.StreamPartTypeFinish, ID: resp.ID, FinishReason: finishOut(ev.Finish), Usage: usageOut(usage), ProviderMetadata: v1.ProviderMetadata{}})
				return
			}
			if !ok {
				return
			}
		}
		// A v2 model ends with Finish or an error; anything else is a cut stream.
		send(v1.StreamPart{Type: v1.StreamPartTypeError, Error: cmp.Or(ctx.Err(), error(v1.NewIncompleteStreamError()))})
	}, nil
}

func (l *lm) partEnd(send func(v1.StreamPart) bool, id string, idx int, p *v2.Part) bool {
	switch p.Kind {
	case v2.PartText:
		return send(v1.StreamPart{Type: v1.StreamPartTypeTextEnd, ID: id})
	case v2.PartReasoning:
		return send(v1.StreamPart{Type: v1.StreamPartTypeReasoningEnd, ID: id, ProviderMetadata: metaOut(p)})
	case v2.PartToolCall:
		c := p.ToolCall
		return send(v1.StreamPart{Type: v1.StreamPartTypeToolInputEnd, ID: id}) &&
			send(v1.StreamPart{Type: v1.StreamPartTypeToolCall, ID: id, ToolCallName: c.Name, ToolCallInput: inputOut(c)})
	case v2.PartProvider:
		c, _ := contentOut(p, idx)
		tc := c.(v1.ToolCallContent)
		return send(v1.StreamPart{Type: v1.StreamPartTypeToolCall, ID: tc.ToolCallID, ToolCallName: tc.ToolName, ToolCallInput: tc.Input, ProviderExecuted: true, ProviderMetadata: tc.ProviderMetadata})
	}
	return true
}
