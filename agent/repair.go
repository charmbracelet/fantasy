package agent

import (
	"context"
	"fmt"
	"slices"

	"charm.land/fantasy/v2"
)

// callError says why c cannot run as sent: an unknown tool or input the
// model got wrong. Repair may fix exactly these.
func callError(t *Tool, c fantasy.ToolCall) error {
	switch {
	case t == nil:
		return fmt.Errorf("unknown tool %q", c.Name)
	case c.Invalid:
		return errInvalidInput
	case c.Input.Kind() != '{':
		return errNotObject
	}
	return nil
}

// repair asks Agent.Repair to fix call i once and re-validates the result.
// A declined or still-invalid repair returns the original error.
func (b *batch) repair(ctx context.Context, i int) (*Tool, error) {
	orig := b.calls[i]
	cause := callError(b.a.tool(orig.Name), orig)
	fixed, ok := b.a.Repair(ctx, orig, cause)
	if !ok {
		return nil, cause
	}
	fixed.ID = orig.ID
	if fixed.ItemID == "" {
		fixed.ItemID = orig.ItemID
	}
	t := b.a.tool(fixed.Name)
	if callError(t, fixed) != nil || !fixed.Input.IsValid() {
		return nil, cause
	}
	b.calls[i] = fixed
	b.repaired[i] = &fixed
	b.send(ToolRepaired{Original: cloneToolCall(orig), Repaired: cloneToolCall(fixed)})
	return t, nil
}

// recordCalls rewrites calls in the assistant message that made them, so history
// shows what ran: what is "repaired" or "rewritten". Parts are copied:
// earlier responses keep theirs.
func (s *State) recordCalls(calls []fantasy.ToolCall, what string) error {
	if len(calls) == 0 {
		return nil
	}
	ai := s.caller(func(id string) bool { return id == calls[0].ID })
	if ai < 0 {
		return fmt.Errorf("agent: %s calls but no assistant message", what)
	}
	msgs := slices.Clone(s.Messages)
	parts := slices.Clone(msgs[ai].Parts)
	for _, c := range calls {
		j := slices.IndexFunc(parts, func(p fantasy.Part) bool {
			return p.Kind == fantasy.PartToolCall && p.ToolCall != nil && p.ToolCall.ID == c.ID
		})
		if j < 0 {
			return fmt.Errorf("agent: %s call %q is not in the assistant message", what, c.ID)
		}
		cc := cloneToolCall(c)
		parts[j].ToolCall = &cc
	}
	msgs[ai].Parts = parts
	s.Messages = msgs
	return nil
}
