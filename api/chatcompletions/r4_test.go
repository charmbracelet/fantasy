package chatcompletions

import (
	"testing"
	"time"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/transport"
)

// TestDecodeRequestRawValues: a raw value the request decoder passes
// through is walked to its end whatever it holds: invalid UTF-8 travels, a
// repeated name behind it is refused, and malformed JSON fails.
func TestDecodeRequestRawValues(t *testing.T) {
	for raw, ok := range map[string]bool{
		`["\ud800"]`: true,
		"[\"\xff\"]": true,
		`[tru]`:      false,
		`[1.]`:       false,
		`{"b":"\ud800","role":"user","role":"admin"}`: false,
		"{\"b\":\"\xff\",\"role\":1,\"role\":2}":      false,
	} {
		body := `{"model":"m","messages":[{"role":"user","content":"hi"}],"custom":` + raw + `}`
		got := make(chan error, 1)
		var d *Decoded
		go func() {
			var err error
			d, err = DecodeRequest([]byte(body))
			got <- err
		}()
		select {
		case err := <-got:
			if (err == nil) != ok {
				t.Errorf("%q: err %v, want ok %v", raw, err, ok)
			}
			if err != nil && fantasy.KindOf(err) != fantasy.ErrInvalidRequest {
				t.Errorf("%q: %v", raw, err)
			}
			if err == nil {
				if v := string(extraOf(d.Request)["custom"]); v != raw {
					t.Errorf("%q kept as %q", raw, v)
				}
				if w, err := NewRequest(d.Request, nil); err != nil {
					t.Errorf("%q: %v", raw, err)
				} else if _, err := encode(w, nil); err != nil {
					t.Errorf("%q does not encode again: %v", raw, err)
				}
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%q: DecodeRequest does not return", raw)
		}
	}
}

// TestErrorWording: kinds servers name only in the message.
func TestErrorWording(t *testing.T) {
	for msg, want := range map[string]fantasy.ErrorKind{
		"Input is too long for requested model.":                                                      fantasy.ErrContextOverflow,
		"input length and `max_tokens` exceed context limit: 1 + 2 > 3":                               fantasy.ErrContextOverflow,
		"the request exceeds the available context size. try increasing the context size":             fantasy.ErrContextOverflow,
		"This model's maximum prompt length is 131072 but the request contains 200000 tokens.":        fantasy.ErrContextOverflow,
		"messages.1.content.0: Invalid `signature` in `thinking` block":                               fantasy.ErrReasoningRejected,
		"`thinking` or `redacted_thinking` blocks in the latest assistant message cannot be modified": fantasy.ErrReasoningRejected,
		"thinking is not supported by this model":                                                     fantasy.ErrInvalidRequest,
	} {
		fe := statusError(&transport.StatusError{Status: 400, Body: []byte(`{"error":{"message":"` + msg + `","type":"invalid_request_error"}}`)})
		if fe.Kind != want {
			t.Errorf("status %q: %v, want %v", msg, fe.Kind, want)
		}
		_, _, err := collect(sseBody(`{"id":"r","choices":[]}`, `{"error":{"code":400,"message":"`+msg+`"}}`))
		if got := fantasy.KindOf(err); got != want {
			t.Errorf("mid-stream %q: %v, want %v", msg, got, want)
		}
	}
}

// TestRawJSONErrorAsEventStream: an error body labelled text/event-stream
// without SSE framing is the error, not an empty stream.
func TestRawJSONErrorAsEventStream(t *testing.T) {
	for _, body := range []string{
		`{"error":{"code":429,"message":"slow down"}}`,
		"\n {\n  \"error\": {\"code\": 429, \"message\": \"slow down\"}\n}\n",
		`[{"error":{"code":429,"message":"slow down"}}]`,
	} {
		_, err := r4Generate(t, "text/event-stream", body)
		fe, ok := err.(*fantasy.Error)
		if !ok || fe.Kind != fantasy.ErrRateLimit || fe.Message != "slow down" {
			t.Errorf("%q: %v", body, err)
		}
	}
	// A whole completion under the wrong type is still a reply.
	r, err := r4Generate(t, "text/event-stream", `{"id":"c","choices":[{"index":0,"message":{"content":"ok"},"finish_reason":"stop"}]}`)
	if err != nil || r.Text() != "ok" {
		t.Errorf("reply: %+v %v", r, err)
	}
}

// TestRefusalFinish: a refusal ends with finish_reason stop on the wire but
// is a content filter, as in the Responses API.
func TestRefusalFinish(t *testing.T) {
	const call = `"tool_calls":[{"index":0,"id":"c","type":"function","function":{"name":"f","arguments":"{}"}}]`
	for _, c := range []struct {
		name, delta, finish string
		want                fantasy.FinishReason
	}{
		{"refusal", `"refusal":"I can't"`, "stop", fantasy.FinishContentFilter},
		{"null refusal", `"content":"ok","refusal":null`, "stop", fantasy.FinishStop},
		{"empty refusal", `"content":"ok","refusal":""`, "stop", fantasy.FinishStop},
		{"refusal cut off", `"refusal":"I can't"`, "length", fantasy.FinishLength},
		{"refusal and a call", `"refusal":"I can't",` + call, "stop", fantasy.FinishToolCalls},
	} {
		r, _, err := collect(sseBody(`{"id":"r","choices":[{"index":0,"delta":{`+c.delta+`}}]}`, `{"choices":[{"index":0,"delta":{},"finish_reason":"`+c.finish+`"}]}`, "[DONE]"))
		if err != nil || r.Finish != c.want || r.Info.FinishRaw != c.finish {
			t.Errorf("%s: finish %v raw %q err %v, want %v", c.name, r.Finish, r.Info.FinishRaw, err, c.want)
		}
	}
	r, err := r4Generate(t, "application/json", `{"id":"r","choices":[{"index":0,"message":{"role":"assistant","content":null,"refusal":"no"},"finish_reason":"stop"}]}`)
	if err != nil || r.Finish != fantasy.FinishContentFilter || r.Text() != "no" {
		t.Errorf("reply: %+v %v", r, err)
	}
}

// TestFloatCreated: some servers stamp chunks with a fractional time.
func TestFloatCreated(t *testing.T) {
	for in, want := range map[string]int64{
		"1712345678.123": 1712345678, "1712345678": 1712345678, "1.7123456785e9": 1712345678, "null": 0,
	} {
		var d ChunkDecoder
		var c Chunk
		if err := d.Decode([]byte(`{"id":"r","created":`+in+`,"choices":[]}`), &c); err != nil || c.Created != want {
			t.Errorf("%s: %d %v, want %d", in, c.Created, err, want)
		}
	}
	r, _, err := collect(sseBody(`{"id":"r","created":1712345678.123,"choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`, "[DONE]"))
	if err != nil || r.Text() != "ok" {
		t.Errorf("stream: %+v %v", r, err)
	}
}

// TestDecodedEncodeOptions: the reply answers what the request asked for.
func TestDecodedEncodeOptions(t *testing.T) {
	for opts, usage := range map[string]UsageMode{
		"": UsageOmit, `,"stream_options":{"include_usage":false}`: UsageOmit, `,"stream_options":{"include_usage":true}`: UsageTrailing,
	} {
		d, err := DecodeRequest([]byte(`{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]` + opts + `}`))
		if err != nil {
			t.Fatal(err)
		}
		if o := d.EncodeOptions("public"); o.Model != "public" || o.Usage != usage || o.ID != "" || o.Created != 0 || o.UsageExtra != nil {
			t.Errorf("%q: %+v, want usage %v", opts, o, usage)
		}
	}
	if o := (*Decoded)(nil).EncodeOptions("m"); o.Model != "m" || o.Usage != UsageOmit {
		t.Errorf("nil: %+v", o)
	}
}

// TestForeignReply: a 200 whose JSON is some gateway's error, not a
// completion, fails for good; it used to be retried as an empty stream.
func TestForeignReply(t *testing.T) {
	for body, message := range map[string]string{
		`{"message":"Unauthorized"}`:              "Unauthorized",
		`{"detail":"Unauthorized"}`:               "Unauthorized",
		`{"error":"Unauthorized"}`:                "Unauthorized",
		`{"error":{"message":"Unauthorized"}}`:    "Unauthorized",
		`{"object":"error","message":"no model"}`: "no model",
		`{"detail":[{"msg":"field required"}]}`:   `{"detail":[{"msg":"field required"}]}`,
		`{}`:                                      `{}`,
	} {
		for _, ctype := range []string{"application/json", "text/event-stream"} {
			_, err := r4Generate(t, ctype, body)
			fe, ok := err.(*fantasy.Error)
			if !ok || fe.Message != message || fe.Kind != fantasy.ErrUnknown || fe.Retryable() || string(fe.Body) != body {
				t.Errorf("%s as %s: %v, want message %q", body, ctype, err, message)
			}
		}
	}
	// A numeric code is the HTTP status it stands for.
	if _, err := r4Generate(t, "application/json", `{"code":401,"message":"no"}`); fantasy.KindOf(err) != fantasy.ErrAuth {
		t.Errorf("code 401: %v", err)
	}
	for _, body := range []string{
		`{"id":"c","choices":[{"message":{"content":"ok"},"finish_reason":"stop"}],"message":"note"}`,
		`{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}],"message":"note"}`,
	} {
		if _, err := r4Generate(t, "application/json", body); err != nil {
			t.Errorf("%s: %v", body, err)
		}
	}
}

// TestUpstreamParam: the param of the upstream's own error, behind
// OpenRouter's metadata.raw, is the one that names what to fix.
func TestUpstreamParam(t *testing.T) {
	const body = `{"error":{"message":"Provider returned error","code":400,"metadata":{"raw":"{\"error\":{\"message\":\"bad\",\"type\":\"invalid_request_error\",\"param\":\"temperature\"}}"}}}`
	fe := statusError(&transport.StatusError{Status: 400, Body: []byte(body)})
	if fe.Param != "temperature" || fe.Message != "bad" {
		t.Errorf("status: %q %q", fe.Param, fe.Message)
	}
	_, err := r4Generate(t, "text/event-stream", "data: "+body+"\n\n")
	if fe, ok := err.(*fantasy.Error); !ok || fe.Param != "temperature" {
		t.Errorf("mid-stream: %v", err)
	}
}
