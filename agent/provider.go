package agent

import "charm.land/fantasy/v2"

// Calls the API ran itself are never dispatched or answered by the agent;
// their results arrive in the response. Everything about them lives here.

func providerRan(c fantasy.ToolCall) bool { return c.Provider }

// providerIDs pairs provider results with renamed provider calls: per
// original ID, a FIFO of assigned IDs, consumed in call order.
type providerIDs map[string][]string

func (c *callIDs) noteProviderCall(tc fantasy.ToolCall, orig string) {
	if !providerRan(tc) {
		return
	}
	if c.provider == nil {
		c.provider = make(providerIDs)
	}
	c.provider[orig] = append(c.provider[orig], tc.ID)
}

// renameProviderResult points a provider result at its call's assigned ID.
func (c *callIDs) renameProviderResult(p *fantasy.Part) {
	q := c.provider[p.ToolResult.CallID]
	if len(q) == 0 {
		return
	}
	tr := *p.ToolResult
	tr.CallID, c.provider[tr.CallID] = q[0], q[1:]
	p.ToolResult = &tr
}
