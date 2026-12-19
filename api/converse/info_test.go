package converse

import (
	"bytes"
	"encoding/json/jsontext"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/sse"
	"charm.land/fantasy/v2/transport"
)

func runReply(t *testing.T, body string, capture bool) (*fantasy.Response, []fantasy.Event, error) {
	t.Helper()
	r, err := decodeReply(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	s := &stream{model: "m", capture: capture}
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
	evs, err := collect(t, &stream{model: "m", capture: true}, src)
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
	r, _, err := runReply(t, body, true)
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

// TestConverseCaptureExtraOff: with CaptureExtra off (the default), a
// response carrying unmodeled members yields no ResponseInfo.Extra and the
// same events as the capture-on decode; the flag works from Options on the
// request and on the client.
func TestConverseCaptureExtraOff(t *testing.T) {
	evs := []ev{
		evStart,
		{EventContentBlockDelta, `{"contentBlockIndex":0,"delta":{"text":"hi"},"p":"abc"}`},
		{EventContentBlockStop, `{"contentBlockIndex":0,"p":"abc"}`},
		{EventMessageStop, `{"stopReason":"end_turn","additionalModelResponseFields":{"x":1}}`},
		{EventMetadata, `{"usage":{"inputTokens":1,"outputTokens":1},"metrics":{"latencyMs":546},"trace":{"x":2},"serviceTier":"standard"}`},
	}
	reply := `{"output":{"message":{"role":"assistant","content":[{"text":"hi"}]}},"stopReason":"end_turn","usage":{"inputTokens":1,"outputTokens":1},"metrics":{"latencyMs":1},"trace":{"x":1},"serviceTier":"priority"}`
	// Request Options on the stream path, client Options on the reply path.
	off := converseStreamEvents(t, evs, nil, nil)
	on := converseStreamEvents(t, evs, &Options{CaptureExtra: true}, nil)
	checkCaptureExtraOff(t, off, on)
	off = converseReplyEvents(t, reply, nil, nil)
	on = converseReplyEvents(t, reply, nil, &Options{CaptureExtra: true})
	checkCaptureExtraOff(t, off, on)
}

func converseStreamEvents(t *testing.T, evs []ev, reqOpts, clientOpts *Options) []fantasy.Event {
	t.Helper()
	c := &Client{
		Transport: transport.Client{BaseURL: "http://x", HTTP: &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			r.Body.Close()
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/vnd.amazon.eventstream"}}, Body: http.NoBody, Request: r}, nil
		})}},
		Adapter: Adapter{Events: func(*http.Response) sse.Source { return &source{evs: evs} }},
	}
	return converseEvents(t, c, reqOpts, clientOpts)
}

func converseReplyEvents(t *testing.T, body string, reqOpts, clientOpts *Options) []fantasy.Event {
	t.Helper()
	return converseEvents(t, jsonClient(200, nil, body, nil), reqOpts, clientOpts)
}

func converseEvents(t *testing.T, c *Client, reqOpts, clientOpts *Options) []fantasy.Event {
	t.Helper()
	if clientOpts != nil {
		c.Options = *clientOpts
	}
	req := &fantasy.Request{Model: "us.amazon.nova-micro-v1:0", MaxTokens: 16, Messages: []fantasy.Message{fantasy.User("hi")}}
	if reqOpts != nil {
		req.Options = []fantasy.Option{reqOpts}
	}
	var evs []fantasy.Event
	for ev, err := range c.Stream(t.Context(), req) {
		if err != nil {
			t.Fatal(err)
		}
		evs = append(evs, ev)
	}
	return evs
}

// checkCaptureExtraOff asserts that off has no Extra anywhere, on captured
// some, and both otherwise emit identical events.
func checkCaptureExtraOff(t *testing.T, off, on []fantasy.Event) {
	t.Helper()
	if len(off) != len(on) {
		t.Fatalf("event count %d, want %d", len(off), len(on))
	}
	for _, ev := range off {
		if ev.Info != nil && ev.Info.Extra != nil {
			t.Fatalf("Extra captured with CaptureExtra off on %v: %v", ev.Kind, ev.Info.Extra)
		}
	}
	captured := false
	strip := func(evs []fantasy.Event) []fantasy.Event {
		out := make([]fantasy.Event, len(evs))
		for i, ev := range evs {
			if ev.Info != nil {
				if len(ev.Info.Extra) > 0 {
					captured = true
				}
				info := *ev.Info
				info.Extra = nil
				ev.Info = &info
			}
			out[i] = ev
		}
		return out
	}
	a, b := strip(off), strip(on)
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("events differ from the capture-on decode:\noff %+v\non  %+v", a, b)
	}
	if !captured {
		t.Fatal("CaptureExtra on captured nothing")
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
