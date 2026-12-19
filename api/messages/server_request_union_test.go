package messages

import (
	"strings"
	"testing"
)

// TestDecodeRequestSourceUnionRejects: a source is a union, as a content
// block is. A member of another source type would be dropped on the way
// back, so the request is refused naming the member.
func TestDecodeRequestSourceUnionRejects(t *testing.T) {
	for _, tc := range []struct{ body, param string }{
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"url","url":"https://x/a.png","media_type":"image/png"}}]}]}`, "messages[0].content[0].source.media_type"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"YQ==","url":"https://x/a.png"}}]}]}`, "messages[0].content[0].source.url"},
		{`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":[{"type":"document","title":"d","source":{"type":"url","url":"https://x/a.pdf","data":"YQ=="}}]}]}`, "messages[0].content[0].source.data"},
	} {
		fe := checkInvalid(t, tc.body, tc.param)
		if !strings.Contains(fe.Message, "belongs to a source of another type") {
			t.Errorf("%s: message %q does not name the stray source member", tc.body, fe.Message)
		}
	}
}

// TestDecodeRequestDuplicateMembersRejected: a member that appears twice is
// refused naming it. A null tool_choice after a set one used to be absent
// (the last value), and a repeated messages member replaced the earlier
// turns; both merged two members into one, so both are rejected now.
func TestDecodeRequestDuplicateMembersRejected(t *testing.T) {
	base := `{"model":"m","max_tokens":5000,"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]`
	for _, tc := range []struct{ body, param string }{
		{base + `,"tool_choice":{"type":"any"},"tool_choice":null}`, "tool_choice"},
		{base + `,"tool_choice":{"type":"tool","name":"f"},"tool_choice":null}`, "tool_choice"},
		{`{"model":"m","max_tokens":5000,"messages":[{"role":"user","content":"first"}],"messages":[{"role":"user","content":"second"}]}`, "messages"},
	} {
		checkInvalid(t, tc.body, tc.param)
	}
}
