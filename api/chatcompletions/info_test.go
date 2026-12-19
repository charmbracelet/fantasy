package chatcompletions

import (
	"bytes"
	"encoding/json/jsontext"
	"net/http"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
)

func runReply(t *testing.T, reply string) (*fantasy.Response, []fantasy.Event, error) {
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
	})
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
	r, items, err := collect(body)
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
	r, _, err := runReply(t, reply)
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
