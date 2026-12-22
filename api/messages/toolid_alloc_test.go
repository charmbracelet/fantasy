//go:build !race

package messages

import "testing"

// TestValidToolIDsDoNotAllocate: a request whose IDs the API takes, which is
// nearly every one, pays nothing for the rewriting of the others.
func TestValidToolIDsDoNotAllocate(t *testing.T) {
	r := toolTurns([]string{"call_1", "toolu_01-a"}, []string{"", "tooluse_Zz9"})
	if n := testing.AllocsPerRun(100, func() {
		ids := toolIDs{msgs: r.Messages}
		for i := range r.Messages {
			for j := range r.Messages[i].Parts {
				p := &r.Messages[i].Parts[j]
				if c := p.ToolCall; c != nil && ids.id(c.ID) != c.ID {
					t.Fatalf("valid ID %q changed", c.ID)
				}
				if res := p.ToolResult; res != nil && ids.id(res.CallID) != res.CallID {
					t.Fatalf("valid ID %q changed", res.CallID)
				}
			}
		}
	}); n != 0 {
		t.Errorf("%v allocs for valid IDs, want 0", n)
	}
}
