package fantasy

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"reflect"
	"testing"
)

// TestToolCallItemID checks that ItemID persists through the JSON
// round-trip, is omitted when empty, copies with Request.Clone, and is
// passed through Sanitize (encoders, not sanitize, omit it on the wire).
func TestToolCallItemID(t *testing.T) {
	tc := ToolCall{ID: "call_1", ItemID: "fc_item_1", Name: "weather", Input: jsontext.Value(`{}`)}
	msg := Message{Role: RoleAssistant, Parts: []Part{ToolCallPart(tc)}}
	b, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	var back Message
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, msg) {
		t.Fatalf("round trip:\n got %+v\nwant %+v", back, msg)
	}
	plain, _ := json.Marshal(ToolCall{ID: "call_1", Name: "weather", Input: jsontext.Value(`{}`)})
	if string(plain) == string(b) || jsontext.Value(plain).Kind() != '{' || bytes.Contains(plain, []byte("item_id")) {
		t.Fatalf("empty ItemID was written: %s", plain)
	}

	req := &Request{Messages: []Message{msg}}
	clone := req.Clone()
	if got := clone.Messages[0].Parts[0].ToolCall.ItemID; got != "fc_item_1" {
		t.Fatalf("Clone lost ItemID: %q", got)
	}
	clone.Messages[0].Parts[0].ToolCall.ID = "changed"
	if req.Messages[0].Parts[0].ToolCall.ID != "call_1" {
		t.Fatal("Clone edited the original")
	}
	if got := Sanitize([]Message{msg}, "chatcompletions", "m"); !reflect.DeepEqual(got, []Message{msg}) {
		t.Fatalf("Sanitize changed a message: %+v", got)
	}
}

// TestResponseInfoExtra checks the tag, the copy Accumulator makes when
// merging EventStart and EventFinish Info, and that editing the events
// afterwards leaves the collected Response alone.
func TestResponseInfoExtra(t *testing.T) {
	info := ResponseInfo{Extra: map[string]jsontext.Value{"service_tier": jsontext.Value(`"default"`)}}
	b, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b, []byte(`"extra":{"service_tier":"default"}`)) {
		t.Fatalf("Extra not tagged extra,omitzero: %s", b)
	}
	empty, _ := json.Marshal(ResponseInfo{})
	if bytes.Contains(empty, []byte("extra")) {
		t.Fatalf("empty Extra written: %s", empty)
	}

	start := &ResponseInfo{ID: "r", Extra: map[string]jsontext.Value{"a": jsontext.Value(`1`)}}
	var a Accumulator
	a.Add(Event{Kind: EventStart, Info: start})
	finish := &ResponseInfo{FinishRaw: "stop", Extra: map[string]jsontext.Value{
		"a": jsontext.Value(`3`), "b": jsontext.Value(`2`),
	}}
	a.Add(Event{Kind: EventFinish, Finish: FinishStop, Info: finish})
	r := a.Response()
	if got, want := string(r.Info.Extra["a"]), "3"; got != want {
		t.Errorf("finish Extra a = %s, want %s", got, want)
	}
	if got, want := string(r.Info.Extra["b"]), "2"; got != want {
		t.Errorf("finish Extra b = %s, want %s", got, want)
	}
	start.Extra["a"][0] = '9'
	finish.Extra["b"][0] = '8'
	if got := string(r.Info.Extra["a"]); got != "3" {
		t.Errorf("Response shared start Extra: %s", got)
	}
	if got := string(r.Info.Extra["b"]); got != "2" {
		t.Errorf("Response shared finish Extra: %s", got)
	}
}
