package providertest

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"iter"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
)

// check wraps m so every stream it returns is checked against the
// contract in fantasy.Model's doc comment, and logged for the scenario.
func (e *Env) check(m fantasy.Model) fantasy.Model {
	return check(e.T, e.Target.API, m, func(evs []fantasy.Event) {
		e.mu.Lock()
		e.logs = append(e.logs, evs)
		e.mu.Unlock()
	})
}

// Check wraps m so every stream it returns is checked against the contract
// in fantasy.Model's doc comment. Reasoning and provider parts must come
// from ProducerOf(api, model), or for a gateway that passes reasoning
// through in several formats, ProducerOf(api+"/"+format, model).
func Check(t testing.TB, api string, m fantasy.Model) fantasy.Model {
	return check(t, api, m, nil)
}

func check(t testing.TB, api string, m fantasy.Model, log func([]fantasy.Event)) fantasy.Model {
	return fantasy.ModelFunc(func(ctx context.Context, req *fantasy.Request) iter.Seq2[fantasy.Event, error] {
		return func(yield func(fantasy.Event, error) bool) {
			c := &contract{t: t, api: api, log: log, model: req.Model, open: map[int]*openPart{}}
			defer c.done()
			for ev, err := range m.Stream(ctx, req) {
				c.add(ev, err)
				if !yield(ev, err) {
					c.stopped = true
					return
				}
			}
		}
	})
}

type openPart struct {
	kind  fantasy.PartKind
	delta strings.Builder
}

type contract struct {
	t       testing.TB
	api     string
	log     func([]fantasy.Event)
	model   string
	events  []fantasy.Event
	open    map[int]*openPart
	next    int // next dense part index
	n       int // items seen
	err     error
	finish  bool
	stopped bool
}

func (c *contract) fail(format string, args ...any) {
	c.t.Helper()
	c.t.Errorf("stream contract: "+format, args...)
}

func (c *contract) add(ev fantasy.Event, err error) {
	c.n++
	if c.err != nil || c.finish {
		c.fail("item %d after the stream ended (%v, %v)", c.n, ev.Kind, err)
	}
	if err != nil {
		c.err = err
		if _, ok := errors.AsType[*fantasy.Error](err); !ok {
			c.fail("error is %T, not *fantasy.Error: %v", err, err)
		}
		if c.n == 1 && ev != (fantasy.Event{}) {
			c.fail("first-item error with a non-zero event %+v", ev)
		}
		return
	}
	c.events = append(c.events, ev)
	if c.n == 1 {
		if ev.Kind != fantasy.EventStart || ev.Info == nil || ev.Info.Header == nil {
			c.fail("first event %v without Info.Header", ev.Kind)
		} else if ev.Info.ID == "" || ev.Info.Model == "" {
			c.fail("EventStart info %+v lacks ID or Model", ev.Info)
		}
		return
	}
	switch ev.Kind {
	case fantasy.EventStart:
		c.fail("second EventStart")
	case fantasy.EventPartStart:
		if ev.Index != c.next {
			c.fail("PartStart index %d, want dense index %d", ev.Index, c.next)
		}
		if ev.Part == nil || ev.Part.Kind == 0 {
			c.fail("PartStart %d without a part kind", ev.Index)
			return
		}
		if ev.Part.Kind == fantasy.PartToolCall && (ev.Part.ToolCall == nil || ev.Part.ToolCall.ID == "" || ev.Part.ToolCall.Name == "") {
			c.fail("tool call PartStart %d without ID and Name", ev.Index)
		}
		c.next = max(c.next, ev.Index+1)
		c.open[ev.Index] = &openPart{kind: ev.Part.Kind}
	case fantasy.EventTextDelta, fantasy.EventReasoningDelta, fantasy.EventToolInputDelta:
		p := c.open[ev.Index]
		want := map[fantasy.EventKind]fantasy.PartKind{
			fantasy.EventTextDelta:      fantasy.PartText,
			fantasy.EventReasoningDelta: fantasy.PartReasoning,
			fantasy.EventToolInputDelta: fantasy.PartToolCall,
		}[ev.Kind]
		if p == nil || p.kind != want {
			c.fail("delta kind %v for part %d that is not an open %v", ev.Kind, ev.Index, want)
			return
		}
		p.delta.WriteString(ev.Delta)
	case fantasy.EventPartEnd:
		p := c.open[ev.Index]
		if p == nil {
			c.fail("PartEnd %d without an open part", ev.Index)
			return
		}
		delete(c.open, ev.Index)
		c.partEnd(ev, p)
	case fantasy.EventUsage:
		if ev.Usage == nil {
			c.fail("EventUsage without Usage")
		}
	case fantasy.EventFinish:
		c.finish = true
		if len(c.open) > 0 {
			c.fail("finish with %d parts still open", len(c.open))
		}
	default:
		c.fail("unknown event kind %v", ev.Kind)
	}
}

func (c *contract) partEnd(ev fantasy.Event, p *openPart) {
	part := ev.Part
	if part == nil || part.Kind != p.kind {
		c.fail("PartEnd %d part %+v does not match its start kind %v", ev.Index, part, p.kind)
		return
	}
	d := p.delta.String()
	switch part.Kind {
	case fantasy.PartText:
		if part.Text != d {
			c.fail("text part %d is %q, deltas say %q", ev.Index, part.Text, d)
		}
	case fantasy.PartReasoning:
		r := part.Reasoning
		if r == nil {
			c.fail("reasoning part %d without Reasoning", ev.Index)
			return
		}
		if r.Text != d {
			c.fail("reasoning part %d text differs from its deltas", ev.Index)
		}
		if !c.producedHere(r.Producer) {
			c.fail("reasoning producer %q, want %q", r.Producer, fantasy.ProducerOf(c.api, c.model))
		}
	case fantasy.PartToolCall:
		tc := part.ToolCall
		if tc == nil || !tc.Input.IsValid() {
			c.fail("tool call part %d without valid JSON input: %+v", ev.Index, tc)
			return
		}
		if !tc.Invalid && d != "" && !sameJSON(tc.Input, jsontext.Value(d)) {
			c.fail("tool call %d input %s differs from its deltas %s", ev.Index, tc.Input, d)
		}
	case fantasy.PartProvider:
		pv := part.Provider
		if pv == nil || pv.Type == "" || !pv.Data.IsValid() {
			c.fail("provider part %d is incomplete: %+v", ev.Index, pv)
			return
		}
		if !c.producedHere(pv.Producer) {
			c.fail("provider part producer %q, want %q", pv.Producer, fantasy.ProducerOf(c.api, c.model))
		}
	}
}

func (c *contract) producedHere(p string) bool {
	if p == fantasy.ProducerOf(c.api, c.model) {
		return true
	}
	api, model, ok := strings.Cut(p, ":")
	format, sub := strings.CutPrefix(api, c.api+"/")
	return ok && sub && format != "" && model == c.model
}

func (c *contract) done() {
	if c.log != nil {
		c.log(c.events)
	}
	if !c.stopped && c.err == nil && !c.finish {
		c.fail("stream ended without EventFinish or an error")
	}
}

func sameJSON(a, b jsontext.Value) bool {
	return len(BodyDiff(a, b)) == 0
}
