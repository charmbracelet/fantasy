package fantasytest

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"iter"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/cassette"
)

// Check wraps m so that every stream it returns is checked with
// CheckStream, for the model named in each request.
//
// Describe and the optional interfaces of m are still found through the
// returned Model's Unwrap method.
func Check(t testing.TB, api string, m fantasy.Model) fantasy.Model {
	return &checkedModel{t: t, api: api, m: m}
}

// CheckStream returns stream unchanged, failing t for every way its items
// break the stream contract of fantasy.Model:
//
//  1. The first item is EventStart, with Info, or an error with a zero
//     Event. EventStart appears once.
//  2. Parts open with EventPartStart at dense indexes, 0, 1, 2, in
//     order, with a known kind: text, reasoning, tool call, provider,
//     file or tool result. A tool call's PartStart carries its ID and
//     Name; a PartStart carries no annotations, which belong on its
//     PartEnd.
//  3. Every PartStart gets exactly one EventPartEnd, which carries the
//     complete part, of the same kind: a tool call with the ID and Name
//     it started with, a file part with a File, a tool result part with
//     a ToolResult.
//  4. Deltas arrive only between their part's start and end, and match
//     its kind: text, reasoning or tool input. The ended part's text,
//     reasoning text or tool input equals its deltas joined.
//  5. Tool call input is valid JSON. A call marked Invalid (cut off, or
//     arguments that do not parse) holds its raw input as a JSON string,
//     which is the text its deltas carried.
//  6. Reasoning and provider parts come from this model: their Producer,
//     ignoring a "#tag" suffix, is fantasy.ProducerOf(api, model), or for
//     a gateway passing several formats through, ProducerOf(api+"/"+
//     format, model). model is the requested model, or when that is
//     empty the one EventStart reports. Provider parts have a Type and
//     valid JSON Data. EventUsage carries Usage. Annotations, on text
//     parts, have a Type, valid JSON Raw and this model's Producer.
//  7. EventFinish is last and appears once, after every part has ended,
//     and its Finish is set.
//  8. An error ends the stream: nothing follows it, and no EventFinish
//     precedes it. Errors are *fantasy.Error. Anything that follows an
//     error or EventFinish is reported once, however many items there are.
//  9. EventKeepalive carries nothing but its Kind. It may come anywhere
//     before the end, even before EventStart or a first-item error, and
//     the rules above ignore it.
//
// A consumer that stops early is not a violation.
func CheckStream(t testing.TB, api, model string, stream iter.Seq2[fantasy.Event, error]) iter.Seq2[fantasy.Event, error] {
	return checkStream(t, api, model, stream)
}

// checkedModel is what Check returns: m's streams, checked.
type checkedModel struct {
	t   testing.TB
	api string
	m   fantasy.Model
}

func (c *checkedModel) Stream(ctx context.Context, req *fantasy.Request) iter.Seq2[fantasy.Event, error] {
	return checkStream(c.t, c.api, req.Model, c.m.Stream(ctx, req))
}

// Unwrap exposes the model checked, as Middleware wrappers do, so
// Describe and later optional interfaces still find it.
func (c *checkedModel) Unwrap() fantasy.Model { return c.m }

func checkStream(t testing.TB, api, model string, stream iter.Seq2[fantasy.Event, error]) iter.Seq2[fantasy.Event, error] {
	return func(yield func(fantasy.Event, error) bool) {
		c := &contract{t: t, api: api, model: model, open: map[int]*openPart{}}
		defer c.done()
		for ev, err := range stream {
			c.add(ev, err)
			if !yield(ev, err) {
				c.stopped = true
				return
			}
		}
	}
}

// openPart is a part between its EventPartStart and EventPartEnd.
type openPart struct {
	kind  fantasy.PartKind
	id    string // tool call ID and Name from PartStart, empty for the rest
	name  string
	delta strings.Builder
}

type contract struct {
	t      testing.TB
	api    string
	log    func([]fantasy.Event)
	model  string
	events []fantasy.Event
	open   map[int]*openPart
	next   int // next dense part index
	n      int // items seen, keepalives excluded
	err    error
	finish bool
	// ended is set once the first item past an error or EventFinish is
	// reported, so the rest are not reported again.
	ended   bool
	stopped bool
}

func (c *contract) failf(format string, args ...any) {
	c.t.Helper()
	c.t.Errorf("stream contract: "+format, args...)
}

func (c *contract) add(ev fantasy.Event, err error) {
	if c.err != nil || c.finish {
		if !c.ended {
			c.failf("item %d after the stream ended (%v, %v); later items are not reported", c.n+1, ev.Kind, err)
			c.ended = true
		}
		return
	}
	if err == nil && ev.Kind == fantasy.EventKeepalive {
		bare := ev
		bare.Kind = 0
		if !isZeroEvent(bare) {
			c.failf("EventKeepalive carrying data: %+v", ev)
		}
		return
	}
	c.n++
	if err != nil {
		c.err = err
		if _, ok := errors.AsType[*fantasy.Error](err); !ok {
			c.failf("error is %T, not *fantasy.Error: %v", err, err)
		}
		if c.n == 1 && !isZeroEvent(ev) {
			c.failf("first-item error with a non-zero event %+v", ev)
		}
		return
	}
	c.events = append(c.events, ev)
	first := c.n == 1
	if first {
		if ev.Kind != fantasy.EventStart {
			c.failf("first event is %v, not EventStart", ev.Kind)
		}
		if c.model == "" && ev.Info != nil {
			c.model = ev.Info.Model
		}
	}
	if ev.Kind == fantasy.EventStart {
		if !first {
			c.failf("second EventStart")
		}
		if ev.Info == nil {
			c.failf("EventStart without Info")
		}
		return
	}
	switch ev.Kind {
	case fantasy.EventPartStart:
		if ev.Index != c.next {
			c.failf("PartStart index %d, want dense index %d", ev.Index, c.next)
		}
		if ev.Part == nil || ev.Part.Kind == 0 {
			c.failf("PartStart %d without a part kind", ev.Index)
			return
		}
		if !knownKind(ev.Part.Kind) {
			c.failf("PartStart %d has unknown part kind %d", ev.Index, ev.Part.Kind)
			return
		}
		if len(ev.Part.Annotations) > 0 {
			c.failf("PartStart %d carries annotations; they belong on EventPartEnd", ev.Index)
		}
		p := &openPart{kind: ev.Part.Kind}
		if ev.Part.Kind == fantasy.PartToolCall {
			if ev.Part.ToolCall == nil || ev.Part.ToolCall.ID == "" || ev.Part.ToolCall.Name == "" {
				c.failf("tool call PartStart %d without ID and Name", ev.Index)
			} else {
				p.id, p.name = ev.Part.ToolCall.ID, ev.Part.ToolCall.Name
			}
		}
		c.next = max(c.next, ev.Index+1)
		c.open[ev.Index] = p
	case fantasy.EventTextDelta, fantasy.EventReasoningDelta, fantasy.EventToolInputDelta:
		p := c.open[ev.Index]
		var want fantasy.PartKind
		switch ev.Kind {
		case fantasy.EventTextDelta:
			want = fantasy.PartText
		case fantasy.EventReasoningDelta:
			want = fantasy.PartReasoning
		default:
			want = fantasy.PartToolCall
		}
		if p == nil || p.kind != want {
			c.failf("delta kind %v for part %d that is not an open %v", ev.Kind, ev.Index, want)
			return
		}
		p.delta.WriteString(ev.Delta)
	case fantasy.EventPartEnd:
		p := c.open[ev.Index]
		if p == nil {
			c.failf("PartEnd %d without an open part", ev.Index)
			return
		}
		delete(c.open, ev.Index)
		c.partEnd(ev, p)
	case fantasy.EventUsage:
		if ev.Usage == nil {
			c.failf("EventUsage without Usage")
		}
	case fantasy.EventFinish:
		c.finish = true
		if ev.Finish == 0 {
			c.failf("EventFinish without a Finish")
		}
		if len(c.open) > 0 {
			c.failf("finish with %d parts still open", len(c.open))
		}
	default:
		c.failf("unknown event kind %v", ev.Kind)
	}
}

func (c *contract) partEnd(ev fantasy.Event, p *openPart) {
	part := ev.Part
	if part == nil || part.Kind != p.kind {
		c.failf("PartEnd %d part %+v does not match its start kind %v", ev.Index, part, p.kind)
		return
	}
	if !knownKind(part.Kind) {
		c.failf("PartEnd %d has unknown part kind %d", ev.Index, part.Kind)
		return
	}
	d := p.delta.String()
	switch part.Kind {
	case fantasy.PartText:
		if part.Text != d {
			c.failf("text part %d is %q, deltas say %q", ev.Index, part.Text, d)
		}
	case fantasy.PartReasoning:
		r := part.Reasoning
		if r == nil {
			c.failf("reasoning part %d without Reasoning", ev.Index)
			return
		}
		if r.Text != d {
			c.failf("reasoning part %d text differs from its deltas", ev.Index)
		}
		if !c.producedHere(r.Producer) {
			c.failf("reasoning producer %q, want %q", r.Producer, fantasy.ProducerOf(c.api, c.model))
		}
	case fantasy.PartToolCall:
		tc := part.ToolCall
		if tc == nil || !tc.Input.IsValid() {
			c.failf("tool call part %d without valid JSON input: %+v", ev.Index, tc)
			return
		}
		if tc.ID != p.id || tc.Name != p.name {
			c.failf("tool call %d ends as %q %q, but started as %q %q", ev.Index, tc.ID, tc.Name, p.id, p.name)
		}
		if tc.Invalid {
			// The raw input is the cut-off text the deltas carried, quoted.
			var raw string
			if tc.Input.Kind() != '"' || json.Unmarshal(tc.Input, &raw) != nil {
				c.failf("invalid tool call %d input %s is not a JSON string", ev.Index, tc.Input)
			} else if d != "" && raw != d {
				c.failf("invalid tool call %d input %q differs from its deltas %q", ev.Index, raw, d)
			}
		} else if d != "" && !sameJSON(tc.Input, jsontext.Value(d)) {
			c.failf("tool call %d input %s differs from its deltas %s", ev.Index, tc.Input, d)
		}
	case fantasy.PartFile:
		if part.File == nil {
			c.failf("file part %d without File: %+v", ev.Index, part)
			return
		}
	case fantasy.PartToolResult:
		if part.ToolResult == nil {
			c.failf("tool result part %d without ToolResult: %+v", ev.Index, part)
			return
		}
	case fantasy.PartProvider:
		pv := part.Provider
		if pv == nil || pv.Type == "" || !pv.Data.IsValid() {
			c.failf("provider part %d is incomplete: %+v", ev.Index, pv)
			return
		}
		if !c.producedHere(pv.Producer) {
			c.failf("provider part producer %q, want %q", pv.Producer, fantasy.ProducerOf(c.api, c.model))
		}
	}
	if len(part.Annotations) > 0 {
		if part.Kind != fantasy.PartText {
			c.failf("%v part %d carries annotations; only text parts do", part.Kind, ev.Index)
		}
		for i, a := range part.Annotations {
			if a.Type == "" || !a.Raw.IsValid() {
				c.failf("annotation %d of part %d is incomplete: %+v", i, ev.Index, a)
			}
			if !c.producedHere(a.Producer) {
				c.failf("annotation %d of part %d producer %q, want %q", i, ev.Index, a.Producer, fantasy.ProducerOf(c.api, c.model))
			}
		}
	}
}

// producedHere follows fantasy.Reasoning.From, with gateway formats.
func (c *contract) producedHere(p string) bool {
	p, _, _ = strings.Cut(p, "#")
	api, model, ok := strings.Cut(p, ":")
	if !ok || model != c.model {
		return false
	}
	format, sub := strings.CutPrefix(api, c.api+"/")
	return api == c.api || sub && format != ""
}

func (c *contract) done() {
	if c.log != nil {
		c.log(c.events)
	}
	if !c.stopped && c.err == nil && !c.finish {
		c.failf("stream ended without EventFinish or an error")
	}
}

// knownKind reports whether k is a PartKind this version defines.
func knownKind(k fantasy.PartKind) bool {
	return k >= fantasy.PartText && k <= fantasy.PartProvider
}

// isZeroEvent reports whether ev is the zero Event. It compares the
// fields rather than the struct, so Event may gain slice or map fields.
func isZeroEvent(ev fantasy.Event) bool {
	return ev.Kind == 0 && ev.Index == 0 && ev.Delta == "" && ev.Part == nil &&
		ev.Usage == nil && ev.Finish == 0 && ev.Info == nil
}

func sameJSON(a, b jsontext.Value) bool {
	return len(cassette.BodyDiff(a, b)) == 0
}
