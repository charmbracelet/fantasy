package responses

import (
	"runtime"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
)

// TestDecodeRequestManySummaryParts: a reasoning item with many summary
// parts joins their text in order, and in memory proportional to the item:
// adding to a string copied all of it again for every part.
func TestDecodeRequestManySummaryParts(t *testing.T) {
	const n = 3000
	text := strings.Repeat("t", 500)
	var sb strings.Builder
	sb.WriteString(`{"model":"m","input":[{"type":"reasoning","id":"rs_1","summary":[`)
	for i := 0; i < n; i++ {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(`{"type":"summary_text","text":"` + text + `"}`)
	}
	sb.WriteString(`],"encrypted_content":"enc"}]}`)
	body := sb.String()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	req, param := decodeErr(t, body)
	runtime.ReadMemStats(&after)
	// The joined copies alone were n/2 times the text, over 2 GB.
	if grew := after.TotalAlloc - before.TotalAlloc; grew > 50*uint64(len(body)) {
		t.Errorf("decoding a %d byte body allocated %d bytes", len(body), grew)
	}
	if param != "" {
		t.Fatalf("rejected: %s", param)
	}
	var got string
	for _, m := range req.Messages {
		for _, p := range m.Parts {
			if p.Kind == fantasy.PartReasoning && p.Reasoning != nil {
				got = p.Reasoning.Text
			}
		}
	}
	if want := strings.Repeat(text+"\n\n", n-1) + text; got != want {
		t.Fatalf("summary text joined as %d bytes, want %d", len(got), len(want))
	}
}
