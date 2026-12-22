package messages

import (
	"encoding/json/jsontext"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/transport"
)

// TestLowCreditIsQuota: Anthropic reports an empty balance as a 400
// invalid_request_error; no edit to the request fixes it.
func TestLowCreditIsQuota(t *testing.T) {
	const detail = `{"type":"invalid_request_error","message":"Your credit balance is too low to access the Anthropic API. Please go to Plans & Billing to upgrade or purchase credits."}`
	fe := statusError(&transport.StatusError{Status: 400, Body: []byte(`{"type":"error","error":` + detail + `}`)})
	if fe.Kind != fantasy.ErrQuota {
		t.Errorf("status: %v", fe.Kind)
	}
	_, err := r4Generate(t, "text/event-stream", "data: "+evStart+"\n\nevent: error\ndata: "+`{"type":"error","error":`+detail+"}\n\n")
	if fantasy.KindOf(err) != fantasy.ErrQuota {
		t.Errorf("mid-stream: %v", err)
	}
}

// TestLooseStreamErrors: an error sent mid-stream without Anthropic's
// envelope is an error, not an unknown event followed by a cut stream.
func TestLooseStreamErrors(t *testing.T) {
	for _, c := range []struct {
		name, event string
		kind        fantasy.ErrorKind
		message     string
	}{
		{"no type", `data: {"error":{"type":"overloaded_error","message":"busy"}}`, fantasy.ErrOverloaded, "busy"},
		{"no type, numeric code", `data: {"error":{"code":429,"message":"slow"}}`, fantasy.ErrRateLimit, "slow"},
		{"no type, string error", `data: {"error":"boom"}`, fantasy.ErrUnknown, "boom"},
		{"no type, empty error", `data: {"error":{}}`, fantasy.ErrUnknown, "error in stream"},
		{"error event, no type", "event: error\ndata: " + `{"error":{"type":"rate_limit_error","message":"slow"}}`, fantasy.ErrRateLimit, "slow"},
		{"error event, flat", "event: error\ndata: " + `{"type":"overloaded_error","message":"busy"}`, fantasy.ErrOverloaded, "busy"},
		{"error event, message", "event: error\ndata: " + `{"message":"boom"}`, fantasy.ErrUnknown, "boom"},
		{"error event, text", "event: error\ndata: upstream died", fantasy.ErrUnknown, "upstream died"},
		{"error event, as documented", "event: error\ndata: " + `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`, fantasy.ErrOverloaded, "Overloaded"},
	} {
		_, err := r4Generate(t, "text/event-stream", "data: "+evStart+"\n\n"+c.event+"\n\n")
		fe, ok := err.(*fantasy.Error)
		if !ok || fe.Kind != c.kind || fe.Message != c.message || len(fe.Body) == 0 {
			t.Errorf("%s: %+v, want %v %q", c.name, err, c.kind, c.message)
		}
	}
	// A null error, or an event of no type without one, is still skipped.
	if _, err := r4Generate(t, "text/event-stream", "data: "+evStart+"\n\ndata: {\"error\":null}\n\ndata: {}\n\ndata: "+evStop+"\n\n"); err != nil {
		t.Errorf("null error: %v", err)
	}
}

// TestRawJSONErrorAsEventStream: an error body labelled text/event-stream
// without SSE framing is the error, not an empty stream.
func TestRawJSONErrorAsEventStream(t *testing.T) {
	for body, want := range map[string]fantasy.ErrorKind{
		`{"error":{"code":429,"message":"slow down"}}`:                                               fantasy.ErrRateLimit,
		"\n{\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"slow down\"}}": fantasy.ErrOverloaded,
	} {
		_, err := r4Generate(t, "text/event-stream", body)
		fe, ok := err.(*fantasy.Error)
		if !ok || fe.Kind != want || fe.Message != "slow down" {
			t.Errorf("%q: %v", body, err)
		}
	}
}

// TestCompactionDelta: a compaction block's summary, plain and encrypted,
// arrives in a compaction_delta and must be in the block that is replayed.
func TestCompactionDelta(t *testing.T) {
	const start = `{"type":"content_block_start","index":0,"content_block":{"type":"compaction","content":null}}`
	for _, c := range []struct {
		name   string
		deltas []string
		want   string
	}{
		{"whole", []string{`{"type":"compaction_delta","content":"SUMMARY"}`}, `{"type":"compaction","content":"SUMMARY"}`},
		{"pieces", []string{`{"type":"compaction_delta","content":"a\"b\n"}`, `{"type":"compaction_delta","content":"c"}`}, `{"type":"compaction","content":"a\"b\nc"}`},
		{"failed", []string{`{"type":"compaction_delta","content":null}`}, `{"type":"compaction","content":null}`},
		{"encrypted too", []string{`{"type":"compaction_delta","content":"SUMMARY","encrypted_content":"RW5j\"="}`}, `{"type":"compaction","content":"SUMMARY","encrypted_content":"RW5j\"="}`},
		{"encrypted only", []string{`{"type":"compaction_delta","content":null,"encrypted_content":"RW5j"}`}, `{"type":"compaction","content":null,"encrypted_content":"RW5j"}`},
		{"null keeps the last", []string{`{"type":"compaction_delta","content":"S","encrypted_content":"RW5j"}`, `{"type":"compaction_delta","content":null,"encrypted_content":null}`}, `{"type":"compaction","content":"S","encrypted_content":"RW5j"}`},
	} {
		events := []string{evStart, start}
		for _, d := range c.deltas {
			events = append(events, `{"type":"content_block_delta","index":0,"delta":`+d+`}`)
		}
		events = append(events, `{"type":"content_block_stop","index":0}`, evStop)
		r, err := r4Generate(t, "text/event-stream", sseBody(events...))
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Message.Parts) != 1 || r.Message.Parts[0].Provider == nil {
			t.Fatalf("%s: %+v", c.name, r.Message.Parts)
		}
		if p := r.Message.Parts[0].Provider; p.Type != "compaction" || string(p.Data) != c.want {
			t.Errorf("%s: %s, want %s", c.name, p.Data, c.want)
		}
	}
	// A delta of a type yet to come may give content any shape.
	if _, err := r4Generate(t, "text/event-stream", sseBody(evStart, start,
		`{"type":"content_block_delta","index":0,"delta":{"type":"future_delta","content":[{"x":1}],"encrypted_content":{"x":1}}}`, evStop)); err != nil {
		t.Errorf("future delta: %v", err)
	}
}

// TestForeignReply: a 200 whose JSON is some gateway's error, not a
// message, fails for good; it used to end as an empty turn.
func TestForeignReply(t *testing.T) {
	for body, message := range map[string]string{
		`{"message":"Unauthorized"}`:              "Unauthorized",
		`{"detail":"Unauthorized"}`:               "Unauthorized",
		`{"error":"Unauthorized"}`:                "Unauthorized",
		`{"error":{"message":"Unauthorized"}}`:    "Unauthorized",
		`{"error":null,"message":"Unauthorized"}`: "Unauthorized",
		`{"detail":[{"msg":"field required"}]}`:   `{"detail":[{"msg":"field required"}]}`,
		`{"error":{"reason":"nope"}}`:             `{"reason":"nope"}`,
	} {
		for _, ctype := range []string{"application/json", "text/event-stream"} {
			_, err := r4Generate(t, ctype, body)
			fe, ok := err.(*fantasy.Error)
			if !ok || fe.Message != message || fe.Kind != fantasy.ErrUnknown || fe.Retryable() || string(fe.Body) != body {
				t.Errorf("%s as %s: %v, want message %q", body, ctype, err, message)
			}
		}
	}
	for _, body := range []string{
		`{"id":"msg_1","content":[],"message":"note"}`,
		`{"content":[{"type":"text","text":"ok"}],"message":"note"}`,
		`{"content":[],"message":"note"}`,
		`{"stop_reason":"end_turn","message":"note"}`,
	} {
		if _, err := r4Generate(t, "application/json", body); err != nil {
			t.Errorf("%s: %v", body, err)
		}
	}
}

// TestQuotedErrorCode: a gateway's "429" is the status 429 is.
func TestQuotedErrorCode(t *testing.T) {
	for _, code := range []string{`429`, `"429"`} {
		detail := `{"error":{"code":` + code + `,"message":"slow"}}`
		for name, body := range map[string]string{
			"mid-stream": "data: " + evStart + "\n\ndata: " + detail + "\n\n",
			"reply":      detail,
		} {
			_, err := r4Generate(t, "text/event-stream", body)
			if fantasy.KindOf(err) != fantasy.ErrRateLimit {
				t.Errorf("%s, code %s: %v", name, code, err)
			}
		}
	}
}

// TestDecodeFullMembers: content and the stop members are read from a whole
// reply only; a stream's message_start skips them, capture or not.
func TestDecodeFullMembers(t *testing.T) {
	const body = `{"id":"m","content":[{"type":"text","text":"a"}],"stop_reason":"end_turn","stop_sequence":"x"}`
	for _, full := range []bool{false, true} {
		var r Response
		var s []byte
		if err := r.decode(jsontext.NewDecoder(strings.NewReader(body)), &s, full, true); err != nil {
			t.Fatal(err)
		}
		got := r.ID == "m" && len(r.Content) == 1 && r.StopReason == "end_turn" && r.StopSequence == "x"
		none := r.ID == "m" && r.Content == nil && r.StopReason == "" && r.StopSequence == ""
		if full && !got || !full && !none || len(r.infoExtra) != 0 || len(r.Extra) != 0 {
			t.Errorf("full %v: %+v", full, r)
		}
	}
}
