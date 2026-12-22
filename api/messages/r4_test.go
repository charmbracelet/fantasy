package messages

import (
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

// TestCompactionDelta: a compaction block's summary arrives in a
// compaction_delta and must be in the block that is replayed.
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
		`{"type":"content_block_delta","index":0,"delta":{"type":"future_delta","content":[{"x":1}]}}`, evStop)); err != nil {
		t.Errorf("future delta: %v", err)
	}
}
