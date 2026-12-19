package messages

import (
	"strings"
	"testing"

	"charm.land/fantasy/v2/internal/cassette"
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

// TestDecodeRequestDuplicateLastValue: a member that appears twice keeps its
// last value. A null tool_choice after a set one is absent, as the doc says;
// a repeated messages member replaces the earlier turns, not appends to them.
func TestDecodeRequestDuplicateLastValue(t *testing.T) {
	base := `{"model":"m","max_tokens":5000,"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]`
	for _, tc := range []struct{ body, want string }{
		{base + `,"tool_choice":{"type":"any"},"tool_choice":null}`, base + `}`},
		{base + `,"tool_choice":{"type":"tool","name":"f"},"tool_choice":null}`, base + `}`},
		{`{"model":"m","max_tokens":5000,"messages":[{"role":"user","content":"first"}],"messages":[{"role":"user","content":"second"}]}`,
			`{"model":"m","max_tokens":5000,"messages":[{"role":"user","content":[{"type":"text","text":"second"}]}]}`},
	} {
		req, err := DecodeRequest([]byte(tc.body))
		if err != nil {
			t.Fatalf("rejected: %v\n%s", err, tc.body)
		}
		if diff := cassette.BodyDiff(encodeRequest(t, req), []byte(tc.want)); len(diff) > 0 {
			t.Errorf("last value did not win: %v\n%s", diff, tc.body)
		}
	}
}
