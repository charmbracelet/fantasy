package chatcompletions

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

func runReply(t *testing.T, reply string, capture bool) (*fantasy.Response, []fantasy.Event, error) {
	t.Helper()
	var evs []fantasy.Event
	var acc fantasy.Accumulator
	var failure error
	s := newStream("m", nil, func(ev fantasy.Event, err error) bool {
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
	}, capture)
	s.run(nil, []byte(reply), func() http.Header { return nil })
	return acc.Response(), evs, failure
}

// TestChatExtraStream: top-level service_tier and unmodeled members land
// in ResponseInfo.Extra; null and over-4 KiB members do not.
func TestChatExtraStream(t *testing.T) {
	huge := strings.Repeat("a", 4097)
	body := sseBody(
		`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"}}],"service_tier":"priority","prompt_filter_results":[{"x":1}],"nulled":null,"huge":"`+huge+`"}`,
		`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"service_tier":"priority"}`,
	)
	r, items, err := collectCapture(body, true)
	if err != nil {
		t.Fatal(err)
	}
	var start, finish *fantasy.ResponseInfo
	for _, it := range items {
		if it.err != nil {
			t.Fatal(it.err)
		}
		if it.ev.Kind == fantasy.EventStart {
			start = it.ev.Info
		}
		if it.ev.Kind == fantasy.EventFinish {
			finish = it.ev.Info
		}
	}
	if start == nil || finish == nil {
		t.Fatal("missing start or finish")
	}
	for _, info := range []*fantasy.ResponseInfo{start, finish, &r.Info} {
		if got, want := string(info.Extra["service_tier"]), `"priority"`; got != want {
			t.Errorf("service_tier %s, want %s", got, want)
		}
		if got, want := string(info.Extra["prompt_filter_results"]), `[{"x":1}]`; got != want {
			t.Errorf("prompt_filter_results %s, want %s", got, want)
		}
		if _, ok := info.Extra["huge"]; ok {
			t.Error("over-4 KiB member kept")
		}
		if _, ok := info.Extra["nulled"]; ok {
			t.Error("null member kept")
		}
	}
}

// TestChatExtraReply: a whole non-streamed reply carries service_tier too.
func TestChatExtraReply(t *testing.T) {
	reply := `{"id":"c1","object":"chat.completion","created":1,"model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"service_tier":"default"}`
	r, _, err := runReply(t, reply, true)
	if err != nil {
		t.Fatal(err)
	}
	if r.Text() != "hi" {
		t.Fatalf("text %q", r.Text())
	}
	if got, want := string(r.Info.Extra["service_tier"]), `"default"`; got != want {
		t.Errorf("service_tier %s, want %s", got, want)
	}
}

// collectCapture is collect with Options.CaptureExtra set as given.
func collectCapture(body string, capture bool) (*fantasy.Response, []item, error) {
	var items []item
	stream := events(sse.NewReader(strings.NewReader(body)), "m", nil, capture)
	resp, err := fantasy.Collect(func(yield func(fantasy.Event, error) bool) {
		for ev, err := range stream {
			items = append(items, item{ev, err})
			if !yield(ev, err) {
				return
			}
		}
	})
	return resp, items, err
}

func TestChatNoExtra(t *testing.T) {
	body := sseBody(
		`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"}}]}`,
		`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
	)
	r, items, err := collect(body)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		if it.err != nil {
			t.Fatal(it.err)
		}
		if it.ev.Info != nil && len(it.ev.Info.Extra) > 0 {
			t.Fatalf("Extra invented on %v: %v", it.ev.Kind, it.ev.Info.Extra)
		}
	}
	if r.Info.Extra != nil {
		t.Fatalf("Extra invented: %v", r.Info.Extra)
	}
}

// TestChatCaptureExtraOff: with CaptureExtra off (the default), a response
// carrying unmodeled members yields no ResponseInfo.Extra and the same
// events as the capture-on decode; the flag works from Options on the
// request and on the client.
func TestChatCaptureExtraOff(t *testing.T) {
	stream := sseBody(
		`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"}}],"service_tier":"priority","prompt_filter_results":[{"x":1}]}`,
		`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"service_tier":"priority"}`,
	)
	reply := `{"id":"c1","object":"chat.completion","created":1,"model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"service_tier":"default"}`
	for _, tc := range []struct{ name, ctype, body string }{
		{"stream", "text/event-stream", stream},
		{"reply", "application/json", reply},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Request Options on the stream path, client Options on the reply path.
			off := chatStream(t, tc.ctype, tc.body, nil, nil)
			var on []fantasy.Event
			if tc.name == "reply" {
				on = chatStream(t, tc.ctype, tc.body, nil, &Options{CaptureExtra: true})
			} else {
				on = chatStream(t, tc.ctype, tc.body, &Options{CaptureExtra: true}, nil)
			}
			checkCaptureExtraOff(t, off, on)
		})
	}
}

func chatStream(t *testing.T, ctype, body string, reqOpts, clientOpts *Options) []fantasy.Event {
	t.Helper()
	c := &Client{Transport: transport.Client{BaseURL: "http://x/v1", HTTP: &http.Client{Transport: reply(200, ctype, body)}}}
	if clientOpts != nil {
		c.Options = *clientOpts
	}
	req := &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}}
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
	captured := false
	for _, ev := range off {
		if ev.Info != nil && ev.Info.Extra != nil {
			t.Fatalf("Extra captured with CaptureExtra off on %v: %v", ev.Kind, ev.Info.Extra)
		}
	}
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
	if !reflect.DeepEqual(strip(off), strip(on)) {
		t.Fatalf("events differ from the capture-on decode:\noff %+v\non  %+v", strip(off), strip(on))
	}
	if !captured {
		t.Fatal("CaptureExtra on captured nothing")
	}
}

// TestChatItemIDNotSent: ItemID is ignored by the request encoder, so a
// history call with one encodes byte-identically.
func TestChatItemIDNotSent(t *testing.T) {
	encode := func(itemID string) []byte {
		req := &fantasy.Request{Model: "m", Messages: []fantasy.Message{
			fantasy.User("weather?"),
			{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{fantasy.ToolCallPart(fantasy.ToolCall{ID: "call_1", ItemID: itemID, Name: "weather", Input: jsontext.Value(`{}`)})}},
			{Role: fantasy.RoleTool, Parts: []fantasy.Part{fantasy.ToolResultPart(fantasy.ToolResult{CallID: "call_1", Name: "weather", Parts: []fantasy.Part{fantasy.TextPart("40 C")}})}},
		}}
		w, err := NewRequest(req, nil)
		if err != nil {
			t.Fatal(err)
		}
		b, err := encodeBytes(w, nil)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	with, without := encode("fc_secret"), encode("")
	if !bytes.Equal(with, without) {
		t.Fatalf("ItemID changed the request:\nwith %s\nwithout %s", with, without)
	}
	if bytes.Contains(with, []byte("fc_secret")) || bytes.Contains(with, []byte("item_id")) {
		t.Fatalf("ItemID sent: %s", with)
	}
}
