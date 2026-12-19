package converse

import (
	"bytes"
	"encoding/json/jsontext"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
)

func runReply(t *testing.T, body string) (*fantasy.Response, []fantasy.Event, error) {
	t.Helper()
	r, err := decodeReply(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	s := &stream{model: "m"}
	var evs []fantasy.Event
	var acc fantasy.Accumulator
	var failure error
	s.replay(r, func(ev fantasy.Event, err error) bool {
		if failure != nil {
			t.Fatal("yield after error")
		}
		if err != nil {
			failure = err
			return false
		}
		evs = append(evs, ev)
		acc.Add(ev)
		return true
	})
	return acc.Response(), evs, failure
}

// TestConverseExtraStream: unmodeled top-level metadata and messageStop
// members reach ResponseInfo.Extra; padding, null and over-4 KiB members
// do not.
func TestConverseExtraStream(t *testing.T) {
	huge := strings.Repeat("a", 4097)
	src := &source{evs: []ev{
		evStart,
		{EventContentBlockDelta, `{"contentBlockIndex":0,"delta":{"text":"hi"},"p":"abc"}`},
		{EventContentBlockStop, `{"contentBlockIndex":0,"p":"abc"}`},
		{EventMessageStop, `{"stopReason":"end_turn","additionalModelResponseFields":{"x":1}}`},
		{EventMetadata, `{"usage":{"inputTokens":1,"outputTokens":1},"metrics":{"latencyMs":546},"trace":{"x":2},"serviceTier":"standard","nulled":null,"huge":"` + huge + `","p":"ab"}`},
	}}
	evs, err := collect(t, &stream{model: "m"}, src)
	if err != nil {
		t.Fatal(err)
	}
	r := accumulate(evs)
	if got, want := string(r.Info.Extra["metrics"]), `{"latencyMs":546}`; got != want {
		t.Errorf("metrics %s, want %s", got, want)
	}
	if got, want := string(r.Info.Extra["trace"]), `{"x":2}`; got != want {
		t.Errorf("trace %s, want %s", got, want)
	}
	if got, want := string(r.Info.Extra["additionalModelResponseFields"]), `{"x":1}`; got != want {
		t.Errorf("additionalModelResponseFields %s, want %s", got, want)
	}
	if got, want := string(r.Info.Extra["serviceTier"]), `"standard"`; got != want {
		t.Errorf("serviceTier %s, want %s", got, want)
	}
	for _, k := range []string{"p", "nulled", "huge", "usage", "stopReason"} {
		if _, ok := r.Info.Extra[k]; ok {
			t.Errorf("member %q kept", k)
		}
	}
}

// TestConverseExtraReply: a whole reply's unmodeled members reach Extra.
func TestConverseExtraReply(t *testing.T) {
	huge := strings.Repeat("a", 4097)
	body := `{"output":{"message":{"role":"assistant","content":[{"text":"hi"}]}},"stopReason":"end_turn","usage":{"inputTokens":1,"outputTokens":1},"metrics":{"latencyMs":1},"trace":{"x":1},"serviceTier":"priority","huge":"` + huge + `"}`
	r, _, err := runReply(t, body)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(r.Info.Extra["metrics"]), `{"latencyMs":1}`; got != want {
		t.Errorf("metrics %s, want %s", got, want)
	}
	if got, want := string(r.Info.Extra["trace"]), `{"x":1}`; got != want {
		t.Errorf("trace %s, want %s", got, want)
	}
	if got, want := string(r.Info.Extra["serviceTier"]), `"priority"`; got != want {
		t.Errorf("serviceTier %s, want %s", got, want)
	}
	if _, ok := r.Info.Extra["huge"]; ok {
		t.Error("over-4 KiB member kept")
	}
}

func TestConverseNoExtra(t *testing.T) {
	src := &source{evs: []ev{evStart,
		{EventContentBlockDelta, `{"contentBlockIndex":0,"delta":{"text":"hi"},"p":"abc"}`},
		{EventContentBlockStop, `{"contentBlockIndex":0,"p":"abc"}`},
		{EventMessageStop, `{"stopReason":"end_turn"}`},
		{EventMetadata, `{"usage":{"inputTokens":1,"outputTokens":1}}`},
	}}
	evs, err := collect(t, &stream{model: "m"}, src)
	if err != nil {
		t.Fatal(err)
	}
	r := accumulate(evs)
	if r.Info.Extra != nil {
		t.Fatalf("Extra invented: %v", r.Info.Extra)
	}
	for _, ev := range evs {
		if ev.Info != nil && len(ev.Info.Extra) > 0 {
			t.Fatalf("Extra invented on %v: %v", ev.Kind, ev.Info.Extra)
		}
	}
}

// TestConverseItemIDNotSent: ItemID is ignored; requests are byte-identical.
func TestConverseItemIDNotSent(t *testing.T) {
	encode := func(itemID string) []byte {
		req := &fantasy.Request{Model: "us.amazon.nova-micro-v1:0", MaxTokens: 16, Messages: []fantasy.Message{
			fantasy.User("weather?"),
			{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{fantasy.ToolCallPart(fantasy.ToolCall{ID: "call_1", ItemID: itemID, Name: "weather", Input: jsontext.Value(`{}`)})}},
			{Role: fantasy.RoleTool, Parts: []fantasy.Part{fantasy.ToolResultPart(fantasy.ToolResult{CallID: "call_1", Name: "weather", Parts: []fantasy.Part{fantasy.TextPart("40 C")}})}},
		}}
		w, err := NewRequest(req, nil)
		if err != nil {
			t.Fatal(err)
		}
		b, release, err := encode(w, nil)
		if err != nil {
			t.Fatal(err)
		}
		out := bytes.Clone(b)
		release()
		return out
	}
	with, without := encode("fc_secret"), encode("")
	if !bytes.Equal(with, without) {
		t.Fatalf("ItemID changed the request:\nwith %s\nwithout %s", with, without)
	}
	if bytes.Contains(with, []byte("fc_secret")) || bytes.Contains(with, []byte("item_id")) {
		t.Fatalf("ItemID sent: %s", with)
	}
}
