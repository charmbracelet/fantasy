package api_test

import (
	"encoding/json/jsontext"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/messages"
	"charm.land/fantasy/v2/api/responses"
)

// TestEncodeResponseErrorReturnsNoBytes: what was written before the error
// is not JSON, so a server must not be handed it.
func TestEncodeResponseErrorReturnsNoBytes(t *testing.T) {
	bad := jsontext.Value(`{`)
	reply := func(p fantasy.Part) *fantasy.Response {
		return &fantasy.Response{Message: fantasy.Message{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{p}}, Finish: fantasy.FinishStop}
	}
	b, err := messages.EncodeResponse(reply(fantasy.ToolCallPart(fantasy.ToolCall{ID: "a", Name: "f", Input: bad})), messages.EncodeOptions{})
	if err == nil || b != nil {
		t.Errorf("messages: %q, %v, want no bytes and an error", b, err)
	}
	annotated := fantasy.TextPart("x")
	annotated.Annotations = []fantasy.Annotation{{Producer: "responses:m", Raw: bad}}
	b, err = responses.EncodeResponse(reply(annotated), responses.EncodeOptions{})
	if err == nil || b != nil {
		t.Errorf("responses: %q, %v, want no bytes and an error", b, err)
	}
}
