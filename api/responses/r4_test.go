package responses

import (
	"testing"

	"charm.land/fantasy/v2"
)

// TestLooseStreamErrors: an error sent mid-stream without a type, or only
// named by the SSE event, is an error, not an unknown event followed by a
// cut stream; a numeric code is the HTTP status it stands for.
func TestLooseStreamErrors(t *testing.T) {
	for _, c := range []struct {
		name, event string
		kind        fantasy.ErrorKind
		message     string
	}{
		{"no type", `data: {"error":{"code":"rate_limit_exceeded","message":"slow"}}`, fantasy.ErrRateLimit, "slow"},
		{"no type, numeric code", `data: {"error":{"code":429,"message":"slow"}}`, fantasy.ErrRateLimit, "slow"},
		{"no type, string error", `data: {"error":"boom"}`, fantasy.ErrUnknown, "boom"},
		{"no type, slow path", `data: {"error":{"code":503,"message":"\ud83d\ude00 busy"}}`, fantasy.ErrOverloaded, "😀 busy"},
		{"error event, no type", "event: error\ndata: " + `{"error":{"code":"server_error","message":"busy"}}`, fantasy.ErrTransient, "busy"},
		{"error event, flat", "event: error\ndata: " + `{"code":503,"message":"busy"}`, fantasy.ErrOverloaded, "busy"},
		{"error event, text", "event: error\ndata: upstream died", fantasy.ErrUnknown, "upstream died"},
		{"error event, as documented", "event: error\ndata: " + `{"type":"error","code":"rate_limit_exceeded","message":"slow","param":null}`, fantasy.ErrRateLimit, "slow"},
		{"error type, 429", `data: {"type":"error","code":429,"message":"slow"}`, fantasy.ErrRateLimit, "slow"},
		{"error type, nested 503", `data: {"type":"error","error":{"code":503,"message":"busy"}}`, fantasy.ErrOverloaded, "busy"},
		{"failed, 429", `data: {"type":"response.failed","response":{"status":"failed","error":{"code":429,"message":"slow"}}}`, fantasy.ErrRateLimit, "slow"},
		{"400 with overflow wording", `data: {"type":"error","code":400,"message":"exceeds the context window"}`, fantasy.ErrContextOverflow, "exceeds the context window"},
		{"not a status", `data: {"type":"error","code":7,"message":"odd"}`, fantasy.ErrUnknown, "odd"},
	} {
		_, err := r4Generate(t, "text/event-stream", "data: "+evCreated+"\n\n"+c.event+"\n\n")
		fe, ok := err.(*fantasy.Error)
		if !ok || fe.Kind != c.kind || fe.Message != c.message || len(fe.Body) == 0 {
			t.Errorf("%s: %+v, want %v %q", c.name, err, c.kind, c.message)
		}
	}
	if _, err := r4Generate(t, "text/event-stream", sseBody(evCreated, `{"error":null}`, `{"message":"note"}`, evCompleted)); err != nil {
		t.Errorf("no error member: %v", err)
	}
}

// TestRawJSONErrorAsEventStream: an error body labelled text/event-stream
// without SSE framing is the error, not an empty stream.
func TestRawJSONErrorAsEventStream(t *testing.T) {
	_, err := r4Generate(t, "text/event-stream", "\n"+`{"error":{"code":429,"message":"slow down"}}`)
	fe, ok := err.(*fantasy.Error)
	if !ok || fe.Kind != fantasy.ErrRateLimit || fe.Message != "slow down" {
		t.Errorf("%v", err)
	}
}

// TestForeignReply: a 200 whose JSON is some gateway's error, not a
// Response, fails; it used to end as an empty turn that stopped normally.
func TestForeignReply(t *testing.T) {
	for body, message := range map[string]string{
		`{"message":"Unauthorized"}`:            "Unauthorized",
		`{"detail":"Unauthorized"}`:             "Unauthorized",
		`{"error":"Unauthorized"}`:              "Unauthorized",
		`{"error":{"message":"Unauthorized"}}`:  "Unauthorized",
		`{"detail":[{"msg":"field required"}]}`: `{"detail":[{"msg":"field required"}]}`,
		`{"error":{"reason":"nope"}}`:           `{"error":{"reason":"nope"}}`,
	} {
		for _, ctype := range []string{"application/json", "text/event-stream"} {
			_, err := r4Generate(t, ctype, body)
			fe, ok := err.(*fantasy.Error)
			if !ok || fe.Message != message || fe.Kind != fantasy.ErrUnknown {
				t.Errorf("%s as %s: %v, want message %q", body, ctype, err, message)
			}
		}
	}
	for _, body := range []string{
		`{"id":"resp_1","status":"completed","output":[],"message":"note"}`,
		`{"output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}],"message":"note"}`,
	} {
		if _, err := r4Generate(t, "application/json", body); err != nil {
			t.Errorf("%s: %v", body, err)
		}
	}
}
