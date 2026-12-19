package responses

import (
	"bytes"
	"encoding/json/jsontext"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/transport"
)

// replay decodes a whole reply and runs it through the stream, as the
// non-streaming client path does.
func replayBody(t *testing.T, body string, capture bool) (*fantasy.Response, []fantasy.Event) {
	t.Helper()
	r, err := decodeReply(strings.NewReader(body), capture)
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
	if failure != nil {
		t.Fatal(failure)
	}
	return acc.Response(), evs
}

func toolCallEvents(evs []fantasy.Event) (start, end *fantasy.ToolCall) {
	for _, ev := range evs {
		if ev.Part == nil || ev.Part.ToolCall == nil {
			continue
		}
		if ev.Kind == fantasy.EventPartStart {
			start = ev.Part.ToolCall
		}
		if ev.Kind == fantasy.EventPartEnd {
			end = ev.Part.ToolCall
		}
	}
	return start, end
}

// TestFunctionCallItemID: the fc_ item id is ItemID on the started and
// ended tool call; call_id stays ID; a reasoning item's id stays Reasoning.ID.
func TestFunctionCallItemID(t *testing.T) {
	body := sseBody(evCreated,
		`{"type":"response.output_item.added","output_index":0,"item":{"id":"rs_item","type":"reasoning","summary":[]}}`,
		`{"type":"response.output_item.done","output_index":0,"item":{"id":"rs_item","type":"reasoning","summary":[{"type":"summary_text","text":"think"}]}}`,
		`{"type":"response.output_item.added","output_index":1,"item":{"id":"fc_item","type":"function_call","call_id":"call_1","name":"weather","arguments":""}}`,
		`{"type":"response.function_call_arguments.delta","output_index":1,"delta":"{}"}`,
		`{"type":"response.output_item.done","output_index":1,"item":{"id":"fc_item","type":"function_call","call_id":"call_1","name":"weather","arguments":"{}","status":"completed"}}`,
		evCompleted)
	r, evs, err := run(t, body)
	if err != nil {
		t.Fatal(err)
	}
	start, end := toolCallEvents(evs)
	if start == nil || end == nil || start.ItemID != "fc_item" || end.ItemID != "fc_item" ||
		start.ID != "call_1" || end.ID != "call_1" || r.Message.Parts[1].ToolCall.ItemID != "fc_item" {
		t.Fatalf("ItemID lost: start %+v end %+v response %+v", start, end, r.Message.Parts)
	}
	if rs := r.Message.Parts[0].Reasoning; rs.ID != "rs_item" {
		t.Fatalf("reasoning id %q", rs.ID)
	}
}

// TestFunctionCallItemIDReply and TestNoItemID: the whole-reply path
// carries the item id too, and a call without one keeps ItemID empty.
func TestFunctionCallItemIDReply(t *testing.T) {
	body := `{"id":"resp_1","model":"m","status":"completed","output":[{"id":"fc_reply","type":"function_call","call_id":"call_2","name":"weather","arguments":"{}"}]}`
	r, evs := replayBody(t, body, false)
	start, end := toolCallEvents(evs)
	if start.ItemID != "fc_reply" || end.ItemID != "fc_reply" || end.ID != "call_2" ||
		r.Message.ToolCalls()[0].ItemID != "fc_reply" {
		t.Fatalf("reply ItemID: start %+v end %+v", start, end)
	}
}

func TestNoItemID(t *testing.T) {
	body := sseBody(evCreated,
		`{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","call_id":"call_1","name":"weather","arguments":""}}`,
		`{"type":"response.function_call_arguments.delta","output_index":0,"delta":"{}"}`,
		`{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","call_id":"call_1","name":"weather","arguments":"{}","status":"completed"}}`,
		evCompleted)
	r, evs, err := run(t, body)
	if err != nil {
		t.Fatal(err)
	}
	start, end := toolCallEvents(evs)
	if start.ItemID != "" || end.ItemID != "" || r.Message.ToolCalls()[0].ItemID != "" {
		t.Fatalf("ItemID invented: %+v %+v", start, end)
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

// TestResponseExtraResponses: Extra carries the recorded service_tier,
// incomplete_details and unmodeled members, bounded; start and finish are
// separate snapshots and Collect merges them.
func TestResponseExtraResponses(t *testing.T) {
	huge := strings.Repeat("a", 4097)
	created := `{"type":"response.created","response":{"id":"resp_1","model":"m","status":"in_progress","background":true,"service_tier":"flex","metadata":{"trace":"t"}}}`
	completed := `{"type":"response.completed","response":{"id":"resp_1","model":"m","status":"completed","background":false,"service_tier":"default","incomplete_details":{"reason":"max_output_tokens","x":1},"metadata":{"trace":"u"},"huge":"` + huge + `","nulled":null}}`
	r, evs, err := runCapture(t, sseBody(created, completed), true)
	if err != nil {
		t.Fatal(err)
	}
	start, finish := evs[0].Info, evs[len(evs)-1].Info
	if got, want := string(start.Extra["service_tier"]), `"flex"`; got != want {
		t.Errorf("start service_tier %s, want %s", got, want)
	}
	if got, want := string(start.Extra["metadata"]), `{"trace":"t"}`; got != want {
		t.Errorf("start metadata %s, want %s", got, want)
	}
	if got, want := string(finish.Extra["service_tier"]), `"default"`; got != want {
		t.Errorf("finish service_tier %s, want %s", got, want)
	}
	if got, want := string(finish.Extra["incomplete_details"]), `{"reason":"max_output_tokens","x":1}`; got != want {
		t.Errorf("finish incomplete_details %s, want %s", got, want)
	}
	if string(finish.Extra["background"]) != "false" {
		t.Errorf("finish background %s", finish.Extra["background"])
	}
	if _, ok := finish.Extra["huge"]; ok {
		t.Error("over-4 KiB member kept")
	}
	if _, ok := finish.Extra["nulled"]; ok {
		t.Error("null member kept")
	}
	if got := string(r.Info.Extra["service_tier"]); got != `"default"` {
		t.Errorf("collected service_tier %s", got)
	}
	if got := string(r.Info.Extra["metadata"]); got != `{"trace":"u"}` {
		t.Errorf("collected metadata %s", got)
	}
	if got := string(start.Extra["service_tier"]); got != `"flex"` {
		t.Errorf("finish mutated start Extra: %s", got)
	}

	reply := `{"id":"resp_1","model":"m","status":"completed","background":true,"service_tier":"priority","output":[]}`
	rr, _ := replayBody(t, reply, true)
	if got, want := string(rr.Info.Extra["service_tier"]), `"priority"`; got != want {
		t.Errorf("reply service_tier %s, want %s", got, want)
	}
	if string(rr.Info.Extra["background"]) != "true" {
		t.Errorf("reply background %s", rr.Info.Extra["background"])
	}
}

// TestResponsesCaptureExtraOff: with CaptureExtra off (the default), a
// response carrying unmodeled members yields no ResponseInfo.Extra and the
// same events as the capture-on decode; the flag works from Options on the
// request and on the client.
func TestResponsesCaptureExtraOff(t *testing.T) {
	stream := sseBody(
		`{"type":"response.created","response":{"id":"resp_1","model":"m","status":"in_progress","background":false,"service_tier":"flex","metadata":{"trace":"t"}}}`,
		`{"type":"response.completed","response":{"id":"resp_1","model":"m","status":"completed","background":false,"service_tier":"default","incomplete_details":{"reason":"max_output_tokens"},"usage":{"input_tokens":1,"output_tokens":1}}}`,
	)
	reply := `{"id":"resp_1","model":"m","status":"completed","background":true,"service_tier":"priority","output":[],"usage":{"input_tokens":1,"output_tokens":1}}`
	for _, tc := range []struct{ name, ctype, body string }{
		{"stream", "text/event-stream", stream},
		{"reply", "application/json", reply},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Request Options on the stream path, client Options on the reply path.
			off := responsesEvents(t, tc.ctype, tc.body, nil, nil)
			var on []fantasy.Event
			if tc.name == "reply" {
				on = responsesEvents(t, tc.ctype, tc.body, nil, &Options{CaptureExtra: true})
			} else {
				on = responsesEvents(t, tc.ctype, tc.body, &Options{CaptureExtra: true}, nil)
			}
			checkCaptureExtraOff(t, off, on)
		})
	}
}

func responsesEvents(t *testing.T, ctype, body string, reqOpts, clientOpts *Options) []fantasy.Event {
	t.Helper()
	c := &Client{Transport: transport.Client{BaseURL: "http://x", HTTP: &http.Client{Transport: fixed{body: body, ct: ctype}}}}
	if clientOpts != nil {
		c.Options = *clientOpts
	}
	req := &fantasy.Request{Model: "m", MaxTokens: 16, Messages: []fantasy.Message{fantasy.User("hi")}}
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

// TestItemIDNotSent: a call's ItemID is history metadata, never a wire
// member; a request with and without it encodes to the same bytes.
func TestItemIDNotSent(t *testing.T) {
	encode := func(itemID string) []byte {
		req := &fantasy.Request{Model: "m", MaxTokens: 16, Messages: []fantasy.Message{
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
	if !bytes.Contains(with, []byte(`"call_id":"call_1"`)) {
		t.Fatalf("call id not replayed: %s", with)
	}
}
