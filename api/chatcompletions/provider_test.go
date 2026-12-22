package chatcompletions

import (
	"encoding/json/jsontext"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
)

func providerPart(api, typ, data string) fantasy.Part {
	return fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: fantasy.ProducerOf(api, "m"), Type: typ, Data: jsontext.Value(data)}}
}

// TestForeignProviderPartsDropped: a provider part replays only to the API
// that made it. An Anthropic or Responses block sent as a tool call or a
// content part is a request the API rejects, and leaks one provider's
// output to another.
func TestForeignProviderPartsDropped(t *testing.T) {
	own := providerPart(API, "custom", `{"id":"own","type":"custom","custom":{"name":"g"}}`)
	foreign := providerPart("messages", "server_tool_use", `{"type":"server_tool_use","id":"srv","name":"web_search"}`)
	unknown := fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Type: "x", Data: jsontext.Value(`{"id":"nobody"}`)}}
	r, err := NewRequest(&fantasy.Request{Model: "m", Messages: []fantasy.Message{
		{Role: fantasy.RoleUser, Parts: []fantasy.Part{fantasy.TextPart("hi"), foreign, unknown, providerPart(API, "input_audio", `{"type":"input_audio","input_audio":{"data":"YQ=="}}`)}},
		{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{fantasy.TextPart("ok"), foreign, unknown, own}},
		{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{foreign}},
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	body := encodeString(t, r)
	for _, leak := range []string{"server_tool_use", "web_search", "nobody"} {
		if strings.Contains(body, leak) {
			t.Errorf("%s from a foreign provider part was sent: %s", leak, body)
		}
	}
	if len(r.Messages) != 2 || len(r.Messages[0].Content.Parts) != 2 || len(r.Messages[1].ToolCalls) != 1 {
		t.Fatalf("messages: %s", body)
	}
	if !strings.Contains(body, `"input_audio"`) || !strings.Contains(body, `"own"`) {
		t.Errorf("this API's own provider parts were dropped: %s", body)
	}
}

// TestHookIndexAfterProviderPart: the Extra a Part hook gets for a tool call
// is that call's own, also when a provider part ahead of it took a slot in
// tool_calls. A foreign provider part takes none.
func TestHookIndexAfterProviderPart(t *testing.T) {
	seen := 0
	hook := func(p *fantasy.Part, _ *Message, extra *map[string]jsontext.Value) bool {
		seen++
		id := ""
		switch p.Kind {
		case fantasy.PartToolCall:
			id = p.ToolCall.ID
		case fantasy.PartProvider:
			id = p.Provider.Type
		}
		if *extra == nil {
			*extra = map[string]jsontext.Value{}
		}
		(*extra)["mark"] = jsontext.Value(`"` + id + `"`)
		return false
	}
	call := func(id string) fantasy.Part {
		return fantasy.ToolCallPart(fantasy.ToolCall{ID: id, Name: "f", Input: jsontext.Value(`{}`)})
	}
	r, err := newRequest(&fantasy.Request{Model: "m", Messages: []fantasy.Message{{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{
		providerPart("messages", "foreign", `{}`), call("a"), providerPart(API, "own", `{"id":"p"}`), call("b"), call("c"),
	}}}}, &Options{}, hook)
	if err != nil {
		t.Fatal(err)
	}
	var marks []string
	for _, tc := range r.Messages[0].ToolCalls {
		marks = append(marks, string(tc.Extra["mark"]))
	}
	if got, want := strings.Join(marks, " "), `"a" "own" "b" "c"`; got != want || seen != 4 {
		t.Errorf("hook marked %s in %d calls, want %s in 4", got, seen, want)
	}
}
