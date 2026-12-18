package generatecontent

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"testing"

	"charm.land/fantasy/v2"
)

// TestToolSpecExtra checks that ToolSpec.Extra lands in the function declaration,
// replacing a modeled member, and that the caller's map is not shared
// with the wire request (adapter hooks edit the wire Extra).
func TestToolSpecExtra(t *testing.T) {
	extra := map[string]jsontext.Value{"x_tag": jsontext.Value(`{"a":1}`), "description": jsontext.Value(`"override"`)}
	req := &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}, MaxTokens: 10,
		Tools: []fantasy.ToolSpec{{Name: "t", Description: "d", Schema: jsontext.Value(`{"type":"object"}`), Extra: extra}}}
	w, err := NewRequest(req, nil)
	if err != nil {
		t.Fatal(err)
	}
	w.Tools[0].FunctionDeclarations[0].Extra["hook"] = jsontext.Value("1")
	if _, shared := extra["hook"]; shared {
		t.Error("the wire request shares the caller's Extra map")
	}
	delete(w.Tools[0].FunctionDeclarations[0].Extra, "hook")
	b, release, err := encode(w, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	var body map[string]any
	if err := json.Unmarshal(b, &body); err != nil {
		t.Fatal(err)
	}
	obj := body["tools"].([]any)[0].(map[string]any)["functionDeclarations"].([]any)[0].(map[string]any)
	if tag, _ := obj["x_tag"].(map[string]any); tag["a"] != 1.0 {
		t.Errorf("x_tag missing from %v", obj)
	}
	if obj["description"] != "override" {
		t.Errorf("modeled member not replaced: %v", obj)
	}
}
