package chatcompletions

import (
	"bytes"
	"encoding/json/jsontext"
	"math"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
)

// TestOverflowingCostDecodes: a cost beyond float64 reads as none, not as
// +Inf, which no JSON encoder downstream can write.
func TestOverflowingCostDecodes(t *testing.T) {
	for _, cost := range []string{`1e999`, `-1e999`, `{"usd":1e999}`} {
		r, _, err := collect(sseBody(`{"id":"c","choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5,"cost":` + cost + `}}`))
		if err != nil {
			t.Fatalf("%s: %v", cost, err)
		}
		if r.Usage.CostUSD != 0 || r.Usage.InputTokens != 3 || r.Usage.OutputTokens != 2 {
			t.Errorf("%s: usage %+v", cost, r.Usage)
		}
	}
}

// TestNonFiniteCostEncodes: a cost JSON cannot hold is left out, rather
// than failing a reply that is otherwise whole.
func TestNonFiniteCostEncodes(t *testing.T) {
	for _, cost := range []float64{math.Inf(1), math.Inf(-1), math.NaN()} {
		usage := fantasy.Usage{InputTokens: 3, OutputTokens: 2, CostUSD: cost}
		text := fantasy.TextPart("hi")
		body, err := EncodeResponse(&fantasy.Response{Message: fantasy.Message{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{text}}, Finish: fantasy.FinishStop, Usage: usage}, EncodeOptions{})
		if err != nil {
			t.Fatalf("%v: %v", cost, err)
		}
		if !jsontext.Value(body).IsValid() || bytes.Contains(body, []byte(`"cost"`)) || !bytes.Contains(body, []byte(`"prompt_tokens":3`)) {
			t.Errorf("%v: body %s", cost, body)
		}
		for _, mode := range []UsageMode{UsageTrailing, UsageOnFinish} {
			var out bytes.Buffer
			e := NewStreamEncoder(&out, EncodeOptions{Usage: mode})
			for _, ev := range []fantasy.Event{
				{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "c", Model: "m"}},
				{Kind: fantasy.EventPartStart, Part: &fantasy.Part{Kind: fantasy.PartText}},
				{Kind: fantasy.EventTextDelta, Delta: "hi"},
				{Kind: fantasy.EventPartEnd, Part: &text},
				{Kind: fantasy.EventUsage, Usage: &usage},
				{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
			} {
				if err := e.Event(ev); err != nil {
					t.Fatalf("%v, mode %d: %v", cost, mode, err)
				}
			}
			if s := out.String(); strings.Contains(s, `"cost"`) || !strings.Contains(s, `"prompt_tokens":3`) || !strings.Contains(s, "[DONE]") {
				t.Errorf("%v, mode %d: %s", cost, mode, s)
			}
		}
	}
}

// TestEncodeResponseErrorHasNoBody: a reply that cannot be encoded gives no
// bytes, so a caller cannot send half of one.
func TestEncodeResponseErrorHasNoBody(t *testing.T) {
	body, err := EncodeResponse(&fantasy.Response{Finish: fantasy.FinishStop}, EncodeOptions{
		UsageExtra: usageExtra(map[string]jsontext.Value{"cost": jsontext.Value(`{`)}),
	})
	if err == nil || body != nil {
		t.Fatalf("body %q err %v, want nil and an error", body, err)
	}
}

// TestReasoningPartsWithoutText: pieces that only carry a payload do not
// stand in for the reasoning text the same delta has.
func TestReasoningPartsWithoutText(t *testing.T) {
	type part struct{ text, encrypted string }
	for _, c := range []struct {
		name, delta string
		want        []part
	}{
		{"encrypted only", `"reasoning":"visible","rd":[{"encrypted":"RU5D","producer":"x"}]`, []part{{"visible", ""}, {"", "ENC"}}},
		{"same producer", `"reasoning":"visible","rd":[{"encrypted":"RU5D","producer":"chatcompletions:m"}]`, []part{{"visible", "ENC"}}},
		{"text and encrypted", `"reasoning":"visible","rd":[{"text":"visible","producer":"x"},{"encrypted":"RU5D","producer":"x"}]`, []part{{"visible", "ENC"}}},
	} {
		items, r, err := hooked(sseBody(`{"id":"c","model":"m","choices":[{"index":0,"delta":{`+c.delta+`},"finish_reason":"stop"}]}`, "[DONE]"))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		checkContract(t, items)
		var got []part
		for _, p := range r.Message.Parts {
			got = append(got, part{p.Reasoning.Text, string(p.Reasoning.Encrypted)})
		}
		if len(got) != len(c.want) {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("%s: got %q, want %q", c.name, got, c.want)
			}
		}
	}
}
