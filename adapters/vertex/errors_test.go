package vertex

import (
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/transport"
)

func TestAnthropicErrorEnvelope(t *testing.T) {
	const live = "[{\n  \"error\": {\n    \"code\": 503,\n    \"message\": \"busy\",\n    \"status\": \"UNAVAILABLE\"\n  }\n}\n]\n"
	for _, tc := range []struct {
		name string
		body string
		kind fantasy.ErrorKind // ErrUnknown: left to the messages classifier
		msg  string
	}{
		{"array", live, fantasy.ErrOverloaded, "busy"},
		{"object", `{"error":{"code":503,"message":"busy","status":"UNAVAILABLE"}}`, fantasy.ErrOverloaded, "busy"},
		{"truncated object", `{"error":{"status":"UNAVAILABLE"`, fantasy.ErrUnknown, ""},
		{"truncated array", `[{"error":{"status":"UNAVAILABLE","message":"busy"}}`, fantasy.ErrUnknown, ""},
		{"trailing garbage", `{"error":{"status":"UNAVAILABLE"}} x`, fantasy.ErrUnknown, ""},
		{"two values", `{"error":{"status":"UNAVAILABLE"}}{}`, fantasy.ErrUnknown, ""},
		{"anthropic body", `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`, fantasy.ErrUnknown, ""},
		{"not json", `<html>Bad Request</html>`, fantasy.ErrUnknown, ""},
		{"empty", ``, fantasy.ErrUnknown, ""},
	} {
		err := anthropicError(&transport.StatusError{Status: 400, Body: []byte(tc.body)})
		fe, _ := err.(*fantasy.Error)
		switch {
		case tc.kind == fantasy.ErrUnknown && err != nil:
			t.Errorf("%s: overrode the default with %v", tc.name, err)
		case tc.kind != fantasy.ErrUnknown && (fe == nil || fe.Kind != tc.kind || fe.Message != tc.msg || fe.Status != 400):
			t.Errorf("%s: %#v", tc.name, err)
		}
	}
}
