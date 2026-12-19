package generatecontent

import (
	"bytes"
	"encoding/json/jsontext"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/sse"
	"charm.land/fantasy/v2/transport"
)

func runBody(t *testing.T, body string, capture bool) (*fantasy.Response, []fantasy.Event, error) {
	t.Helper()
	s := newStream("m", nil, capture)
	var evs []fantasy.Event
	var acc fantasy.Accumulator
	var failure error
	s.run(sse.NewReader(strings.NewReader(body)), func(ev fantasy.Event, err error) bool {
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

func replayChunks(t *testing.T, body string, capture bool) (*fantasy.Response, []fantasy.Event, error) {
	t.Helper()
	rs, err := decodeReplies(strings.NewReader(body), capture)
	if err != nil {
		t.Fatal(err)
	}
	s := newStream("m", nil, capture)
	var evs []fantasy.Event
	var acc fantasy.Accumulator
	var failure error
	s.replay(rs, func(ev fantasy.Event, err error) bool {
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

func gcCallEvents(evs []fantasy.Event) (start, end *fantasy.ToolCall) {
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

// TestGenerateContentItemID: functionCall.id is ItemID (and the call ID
// when present) on both the started and ended tool call.
func TestGenerateContentItemID(t *testing.T) {
	body := sseBody(`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"id":"fc_gem","name":"add","args":{"a":1}}}]},"finishReason":"STOP"}],"modelVersion":"gemini-x","responseId":"r1"}`)
	r, evs, err := runBody(t, body, false)
	if err != nil {
		t.Fatal(err)
	}
	start, end := gcCallEvents(evs)
	if start == nil || end == nil || start.ItemID != "fc_gem" || end.ItemID != "fc_gem" || end.ID != "fc_gem" || r.Message.ToolCalls()[0].ItemID != "fc_gem" {
		t.Fatalf("ItemID: start %+v end %+v", start, end)
	}

	// Reply path.
	reply := `{"candidates":[{"content":{"parts":[{"functionCall":{"id":"fc_reply","name":"add","args":{}}}]},"finishReason":"STOP"}],"modelVersion":"gemini-r","responseId":"r2"}`
	rr, revs, err := replayChunks(t, reply, false)
	if err != nil {
		t.Fatal(err)
	}
	rs, re := gcCallEvents(revs)
	if rs.ItemID != "fc_reply" || re.ItemID != "fc_reply" || rr.Message.ToolCalls()[0].ItemID != "fc_reply" {
		t.Fatalf("reply ItemID: %+v %+v", rs, re)
	}
}

func TestGenerateContentNoItemID(t *testing.T) {
	body := sseBody(`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"add","args":{}}}]},"finishReason":"STOP"}]}`)
	r, evs, err := runBody(t, body, false)
	if err != nil {
		t.Fatal(err)
	}
	start, end := gcCallEvents(evs)
	if start.ItemID != "" || end.ItemID != "" || r.Message.ToolCalls()[0].ItemID != "" {
		t.Fatalf("ItemID invented: %+v %+v", start, end)
	}
	if start.ID == "" {
		t.Fatal("made-up call id missing")
	}
	if len(r.Info.Extra) != 0 {
		t.Fatalf("Extra invented: %v", r.Info.Extra)
	}
}

// TestGenerateContentExtra: promptFeedback (with its safetyRatings),
// modelVersion and unmodeled top-level members land in Extra; null and
// over-4 KiB members do not.
func TestGenerateContentExtra(t *testing.T) {
	huge := strings.Repeat("a", 4097)
	chunk := `{"candidates":[{"content":{"role":"model","parts":[{"text":"hi"}]},"finishReason":"STOP"}],"modelVersion":"gemini-x","responseId":"r1","promptFeedback":{"safetyRatings":[{"category":"HARM","probability":"LOW"}]},"serviceTier":"standard","nulled":null,"huge":"` + huge + `"}`
	r, evs, err := runBody(t, sseBody(chunk), true)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range evs {
		if ev.Info == nil || len(ev.Info.Extra) == 0 {
			continue
		}
		if got, want := string(ev.Info.Extra["modelVersion"]), `"gemini-x"`; got != want {
			t.Errorf("modelVersion %s, want %s", got, want)
		}
		if got, want := string(ev.Info.Extra["promptFeedback"]), `{"safetyRatings":[{"category":"HARM","probability":"LOW"}]}`; got != want {
			t.Errorf("promptFeedback %s, want %s", got, want)
		}
		if got, want := string(ev.Info.Extra["serviceTier"]), `"standard"`; got != want {
			t.Errorf("serviceTier %s, want %s", got, want)
		}
		break
	}
	if got, want := string(r.Info.Extra["modelVersion"]), `"gemini-x"`; got != want {
		t.Errorf("collected modelVersion %s, want %s", got, want)
	}
	if _, ok := r.Info.Extra["huge"]; ok {
		t.Error("over-4 KiB member kept")
	}
	if _, ok := r.Info.Extra["nulled"]; ok {
		t.Error("null member kept")
	}

	reply := `{"candidates":[{"content":{"parts":[{"text":"hi"}]},"finishReason":"STOP"}],"modelVersion":"gemini-r","promptFeedback":{"safetyRatings":[]},"responseId":"r2"}`
	rr, _, err := replayChunks(t, reply, true)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(rr.Info.Extra["modelVersion"]), `"gemini-r"`; got != want {
		t.Errorf("reply modelVersion %s, want %s", got, want)
	}
	if got, want := string(rr.Info.Extra["promptFeedback"]), `{"safetyRatings":[]}`; got != want {
		t.Errorf("reply promptFeedback %s, want %s", got, want)
	}
}

// TestGenerateContentCaptureExtraOff: with CaptureExtra off (the default),
// a response carrying unmodeled members yields no ResponseInfo.Extra and
// the same events as the capture-on decode; the flag works from Options on
// the request and on the client.
func TestGenerateContentCaptureExtraOff(t *testing.T) {
	stream := sseBody(`{"candidates":[{"content":{"role":"model","parts":[{"text":"hi"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2},"modelVersion":"gemini-x","promptFeedback":{"safetyRatings":[{"category":"HARM","probability":"LOW"}]},"serviceTier":"standard"}`)
	reply := `{"candidates":[{"content":{"parts":[{"text":"hi"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2},"modelVersion":"gemini-r","promptFeedback":{"safetyRatings":[]}}`
	for _, tc := range []struct{ name, ctype, body string }{
		{"stream", "text/event-stream", stream},
		{"reply", "application/json", reply},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Request Options on the stream path, client Options on the reply path.
			off := generateContentEvents(t, tc.ctype, tc.body, nil, nil)
			var on []fantasy.Event
			if tc.name == "reply" {
				on = generateContentEvents(t, tc.ctype, tc.body, nil, &Options{CaptureExtra: true})
			} else {
				on = generateContentEvents(t, tc.ctype, tc.body, &Options{CaptureExtra: true}, nil)
			}
			checkCaptureExtraOff(t, off, on)
		})
	}
}

func generateContentEvents(t *testing.T, ctype, body string, reqOpts, clientOpts *Options) []fantasy.Event {
	t.Helper()
	c := &Client{Transport: transport.Client{BaseURL: "http://x", HTTP: &http.Client{Transport: fantasyRT(func(r *http.Request) (*http.Response, error) {
		r.Body.Close()
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {ctype}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})}}}
	if clientOpts != nil {
		c.Options = *clientOpts
	}
	req := &fantasy.Request{Model: "gemini-x", Messages: []fantasy.Message{fantasy.User("hi")}}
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

// TestGenerateContentItemIDNotSent: ItemID is never emitted; the call is
// replayed by ID (functionCall.id), and requests are byte-identical.
func TestGenerateContentItemIDNotSent(t *testing.T) {
	encode := func(itemID string) []byte {
		req := &fantasy.Request{Model: "gemini-x", MaxTokens: 16, Messages: []fantasy.Message{
			fantasy.User("add?"),
			{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{fantasy.ToolCallPart(fantasy.ToolCall{ID: "call_1", ItemID: itemID, Name: "add", Input: jsontext.Value(`{}`)})}},
			{Role: fantasy.RoleTool, Parts: []fantasy.Part{fantasy.ToolResultPart(fantasy.ToolResult{CallID: "call_1", Name: "add", Parts: []fantasy.Part{fantasy.TextPart("2")}})}},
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
