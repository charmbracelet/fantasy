package servercodec

import "charm.land/fantasy/v2"

// Contract enforces the stream contract the api packages' stream encoders
// share, and makes a broken one sticky. A part starts once and ends once, its
// deltas and its end are of the kind it started with and lie between the two,
// and nothing is open at EventFinish. An event that breaks a rule is refused
// with ErrInvalidRequest before the encoder writes any of it.
//
// What is already on the wire cannot be taken back, so from the first refusal
// on every event is refused with the same error, a finish included: no reply
// completes without what was refused. Only the encoder's Fail, which asks the
// encoder's State and not the Contract, still writes, ending the reply with
// the API's error frame.
//
// The zero value is ready to use, and checking a delta allocates nothing.
type Contract struct {
	parts  map[int]contractPart
	open   int // parts started and not ended
	broken error
}

type contractPart struct {
	kind  fantasy.PartKind
	ended bool
}

// Check returns the error ev must be refused with: the one that broke the
// stream, that of a stream which ended (state), or that of the rule ev breaks,
// which breaks the stream. api names the errors.
func (c *Contract) Check(api string, state State, ev *fantasy.Event) error {
	if c.broken != nil {
		return c.broken
	}
	if state != Open {
		return state.Err(api)
	}
	if msg := c.check(ev); msg != "" {
		c.broken = &fantasy.Error{Kind: fantasy.ErrInvalidRequest, API: api, Param: "events", Message: msg}
	}
	return c.broken
}

// Latch breaks the stream on err, what the encoder returned for an event that
// passed Check, and returns err: an event it could not write is missing from
// the reply like a refused one. A stream err already ended (a failed write)
// has its State to say so.
func (c *Contract) Latch(state State, err error) error {
	if err != nil && state == Open && c.broken == nil {
		c.broken = err
	}
	return err
}

// check records ev and returns the rule it breaks, "" for none.
func (c *Contract) check(ev *fantasy.Event) string {
	switch ev.Kind {
	case fantasy.EventStart:
		if ev.Info == nil {
			return "start event has no response info"
		}
	case fantasy.EventPartStart:
		return c.start(ev)
	case fantasy.EventTextDelta:
		return c.delta(ev.Index, fantasy.PartText)
	case fantasy.EventReasoningDelta:
		return c.delta(ev.Index, fantasy.PartReasoning)
	case fantasy.EventToolInputDelta:
		return c.delta(ev.Index, fantasy.PartToolCall)
	case fantasy.EventPartEnd:
		return c.end(ev)
	case fantasy.EventFinish:
		if c.open > 0 {
			return "finish event while a part is still open"
		}
	}
	return ""
}

func (c *Contract) start(ev *fantasy.Event) string {
	p := ev.Part
	if p == nil {
		return "part start event has no part"
	}
	if _, ok := c.parts[ev.Index]; ok {
		return "part started twice"
	}
	if p.Kind < fantasy.PartText || p.Kind > fantasy.PartProvider {
		return "part start event has unknown part kind " + p.Kind.String()
	}
	if p.Kind == fantasy.PartToolCall && p.ToolCall == nil {
		return "tool call part has no tool call"
	}
	if c.parts == nil {
		c.parts = make(map[int]contractPart)
	}
	c.parts[ev.Index] = contractPart{kind: p.Kind}
	c.open++
	return ""
}

func (c *Contract) delta(index int, kind fantasy.PartKind) string {
	p, ok := c.parts[index]
	switch {
	case !ok:
		return "delta before its part start"
	case p.ended:
		return "delta after its part end"
	case p.kind != kind:
		return kind.String() + " delta does not match the " + p.kind.String() + " part"
	}
	return ""
}

func (c *Contract) end(ev *fantasy.Event) string {
	p, ok := c.parts[ev.Index]
	switch {
	case ev.Part == nil:
		return "part end event has no part"
	case !ok:
		return "part end before its part start"
	case p.ended:
		return "part ended twice"
	case ev.Part.Kind != p.kind:
		return ev.Part.Kind.String() + " part end does not match the " + p.kind.String() + " part"
	case p.kind == fantasy.PartToolCall && ev.Part.ToolCall == nil:
		return "tool call part has no tool call"
	case p.kind == fantasy.PartReasoning && ev.Part.Reasoning == nil:
		return "reasoning part has no reasoning"
	}
	p.ended = true
	c.parts[ev.Index] = p
	c.open--
	return ""
}
