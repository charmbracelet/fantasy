package messages

import (
	"runtime"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
)

// nestedToolResult is a content array nested depth tool_result blocks
// deep, with a text block at the centre.
func nestedToolResult(depth int) string {
	content := `[{"type":"text","text":"leaf"}]`
	for range depth {
		content = `[{"type":"tool_result","tool_use_id":"t","content":` + content + `}]`
	}
	return content
}

// allocated is the bytes f allocates per byte of body.
func allocated(body string, f func()) float64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return float64(after.TotalAlloc-before.TotalAlloc) / float64(len(body))
}

// maxAllocated is the most a refused body may allocate per byte: a few
// copies for each level read. Reading all 100 levels took over 250.
const maxAllocated = 60

// TestServerDecodeRequestDeepToolResult: a tool_result nested 100 levels
// deep is refused with ErrInvalidRequest, not decoded recursively without
// limit.
func TestServerDecodeRequestDeepToolResult(t *testing.T) {
	body := `{"model":"m","max_tokens":1,"messages":[{"role":"user","content":` + strings.Replace(nestedToolResult(100), "leaf", strings.Repeat("x", 100_000), 1) + `}]}`
	var fe *fantasy.Error
	got := allocated(body, func() { fe = checkInvalid(t, body, "messages[0].content") })
	if !strings.Contains(fe.Message, "nest") {
		t.Errorf("refused for another reason: %v", fe)
	}
	if got > maxAllocated {
		t.Errorf("allocated %.0f bytes per byte of body", got)
	}
	t.Logf("%.1f bytes allocated per byte of body", got)
}

// TestClientDecodeReplyDeepToolResult: the same nesting in a whole reply
// is refused with ErrInvalidRequest (not reported as a malformed reply).
func TestClientDecodeReplyDeepToolResult(t *testing.T) {
	body := `{"id":"msg_1","type":"message","role":"assistant","model":"m","content":` + nestedToolResult(100) + `,"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`
	r, err := decodeReply(strings.NewReader(body), false)
	if r != nil || err == nil {
		t.Fatalf("deep reply accepted: %+v %v", r, err)
	}
	if fantasy.KindOf(err) != fantasy.ErrInvalidRequest {
		t.Fatalf("got %v, want ErrInvalidRequest", err)
	}
	// A tool_result with one level of content is still fine.
	ok := `{"id":"msg_1","type":"message","role":"assistant","model":"m","content":` + nestedToolResult(1) + `,"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`
	if _, err := decodeReply(strings.NewReader(ok), false); err != nil {
		t.Fatalf("one-level tool_result refused: %v", err)
	}
}
