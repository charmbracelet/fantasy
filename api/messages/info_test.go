package messages

import (
	"bytes"
	"encoding/json/jsontext"
	"reflect"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/sse"
)

func collectEvents(t *testing.T, run func(func(fantasy.Event, error) bool)) (*fantasy.Response, []fantasy.Event, error) {
	t.Helper()
	var evs []fantasy.Event
	var acc fantasy.Accumulator
	var failure error
	run(func(ev fantasy.Event, err error) bool {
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

// TestMessagesExtraStream: container/stop_details and unmodeled usage
// members (service_tier, inference_geo) reach ResponseInfo.Extra.
func TestMessagesExtraStream(t *testing.T) {
	body := sseBody(
		`{"type":"message_start","message":{"id":"msg_1","model":"claude","type":"message","role":"assistant","content":[],"container":{"id":"cntr_start"},"stop_details":{"type":"refusal"},"diagnostics":{"x":1},"usage":{"input_tokens":1,"output_tokens":1,"service_tier":"standard","inference_geo":"us"}}}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_details":{"type":"end_turn"}},"usage":{"output_tokens":2}}`,
		`{"type":"message_stop"}`,
	)
	s := &stream{model: "req-model", capture: true}
	r, evs, err := collectEvents(t, func(yield func(fantasy.Event, error) bool) {
		s.run(sse.NewReader(strings.NewReader(body)), yield)
	})
	if err != nil {
		t.Fatal(err)
	}
	var start, finish *fantasy.ResponseInfo
	for _, ev := range evs {
		if ev.Kind == fantasy.EventStart {
			start = ev.Info
		}
		if ev.Kind == fantasy.EventFinish {
			finish = ev.Info
		}
	}
	if start == nil || finish == nil {
		t.Fatal("missing start or finish")
	}
	if got, want := string(start.Extra["container"]), `{"id":"cntr_start"}`; got != want {
		t.Errorf("start container %s, want %s", got, want)
	}
	if got, want := string(start.Extra["stop_details"]), `{"type":"refusal"}`; got != want {
		t.Errorf("start stop_details %s, want %s", got, want)
	}
	if got, want := string(finish.Extra["stop_details"]), `{"type":"end_turn"}`; got != want {
		t.Errorf("finish stop_details %s, want %s", got, want)
	}
	for _, info := range []*fantasy.ResponseInfo{start, finish, &r.Info} {
		if got, want := string(info.Extra["service_tier"]), `"standard"`; got != want {
			t.Errorf("service_tier %s, want %s", got, want)
		}
		if got, want := string(info.Extra["inference_geo"]), `"us"`; got != want {
			t.Errorf("inference_geo %s, want %s", got, want)
		}
		if got, want := string(info.Extra["diagnostics"]), `{"x":1}`; got != want {
			t.Errorf("diagnostics %s, want %s", got, want)
		}
	}
}

// TestMessagesExtraReply: a whole reply carries the same members.
func TestMessagesExtraReply(t *testing.T) {
	reply := `{"id":"msg_1","model":"claude","type":"message","role":"assistant","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","container":{"id":"cntr_reply"},"service_tier":"priority","usage":{"input_tokens":1,"output_tokens":1,"service_tier":"standard"}}`
	r, err := decodeReply(strings.NewReader(reply), true)
	if err != nil {
		t.Fatal(err)
	}
	s := &stream{model: "req-model", capture: true}
	resp, _, err := collectEvents(t, func(yield func(fantasy.Event, error) bool) { s.replay(r, yield) })
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(resp.Info.Extra["container"]), `{"id":"cntr_reply"}`; got != want {
		t.Errorf("container %s, want %s", got, want)
	}
	if got, want := string(resp.Info.Extra["service_tier"]), `"priority"`; got != want {
		t.Errorf("top-level service_tier %s, want %s", got, want)
	}
	if got, want := string(resp.Info.Extra["stop_reason"]), ""; got != want {
		t.Errorf("modeled stop_reason leaked: %s", got)
	}
}

func TestMessagesNoExtra(t *testing.T) {
	body := sseBody(evStart, `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}`, evStop)
	s := &stream{model: "req-model"}
	r, evs, err := collectEvents(t, func(yield func(fantasy.Event, error) bool) {
		s.run(sse.NewReader(strings.NewReader(body)), yield)
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range evs {
		if ev.Info != nil && len(ev.Info.Extra) > 0 {
			t.Fatalf("Extra invented on %v: %v", ev.Kind, ev.Info.Extra)
		}
	}
	if r.Info.Extra != nil {
		t.Fatalf("Extra invented: %v", r.Info.Extra)
	}
}

// TestMessagesCaptureExtraOff: with CaptureExtra off (the default), a
// response carrying unmodeled members yields no ResponseInfo.Extra and the
// same events as the capture-on decode; the flag works from Options on the
// request and on the client.
func TestMessagesCaptureExtraOff(t *testing.T) {
	stream := sseBody(
		`{"type":"message_start","message":{"id":"msg_1","model":"claude","type":"message","role":"assistant","content":[],"container":{"id":"cntr_1"},"usage":{"input_tokens":1,"output_tokens":1,"service_tier":"standard"}}}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_details":{"type":"end_turn"}},"usage":{"output_tokens":2}}`,
		`{"type":"message_stop"}`,
	)
	reply := `{"id":"msg_1","model":"claude","type":"message","role":"assistant","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","container":{"id":"cntr_2"},"service_tier":"priority","usage":{"input_tokens":1,"output_tokens":1}}`
	for _, tc := range []struct{ name, ctype, body string }{
		{"stream", "text/event-stream", stream},
		{"reply", "application/json", reply},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Request Options on the stream path, client Options on the reply path.
			off := messagesEvents(t, tc.ctype, tc.body, nil, nil)
			var on []fantasy.Event
			if tc.name == "reply" {
				on = messagesEvents(t, tc.ctype, tc.body, nil, &Options{CaptureExtra: true})
			} else {
				on = messagesEvents(t, tc.ctype, tc.body, &Options{CaptureExtra: true}, nil)
			}
			checkCaptureExtraOff(t, off, on)
		})
	}
}

func messagesEvents(t *testing.T, ctype, body string, reqOpts, clientOpts *Options) []fantasy.Event {
	t.Helper()
	c := client(&fake{ctype: ctype, body: body})
	if clientOpts != nil {
		c.Options = *clientOpts
	}
	req := &fantasy.Request{Model: "claude", MaxTokens: 16, Messages: []fantasy.Message{fantasy.User("hi")}}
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

// TestMessagesItemIDNotSent: the Messages encoder replays calls by ID and
// never emits ItemID; requests with and without it are byte-identical.
func TestMessagesItemIDNotSent(t *testing.T) {
	encode := func(itemID string) []byte {
		req := &fantasy.Request{Model: "claude", MaxTokens: 16, Messages: []fantasy.Message{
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
