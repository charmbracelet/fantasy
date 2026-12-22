package bedrock

import (
	"bytes"
	"net/http"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/converse"
	"charm.land/fantasy/v2/api/messages"
	"charm.land/fantasy/v2/transport"
)

// TestBedrockErrorWording: a rejected thinking signature and OpenAI's
// overflow wording keep their kinds, as a status, untyped and mid-stream.
func TestBedrockErrorWording(t *testing.T) {
	const signature = "messages.1.content.0: Invalid `signature` in `thinking` block"
	for _, c := range []struct {
		code, msg string
		want      fantasy.ErrorKind
	}{
		{"ValidationException", signature, fantasy.ErrReasoningRejected},
		{"validationException", signature, fantasy.ErrReasoningRejected},
		{"", signature, fantasy.ErrReasoningRejected},
		{"ValidationException", "`thinking` or `redacted_thinking` blocks in the latest assistant message cannot be modified", fantasy.ErrReasoningRejected},
		{"ValidationException", "This model's maximum context length is 131072 tokens", fantasy.ErrContextOverflow},
		{"", "This model's maximum context length is 131072 tokens", fantasy.ErrContextOverflow},
		{"ValidationException", "thinking.budget_tokens: must be at least 1024", fantasy.ErrInvalidRequest},
		{"InvalidSignatureException", "The request signature does not match", fantasy.ErrAuth},
	} {
		if got := exceptionKind(c.code, c.msg); got != c.want {
			t.Errorf("%q %q: %v, want %v", c.code, c.msg, got, c.want)
		}
	}
	se := &transport.StatusError{Status: 400, Header: http.Header{"X-Amzn-Errortype": {"ValidationException"}},
		Body: []byte(`{"message":"` + signature + `"}`)}
	for _, api := range []string{messages.API, converse.API} {
		if fe := classifyStatus(se, api); fe.Kind != fantasy.ErrReasoningRejected || fe.Message != signature {
			t.Errorf("%s: %v %q", api, fe.Kind, fe.Message)
		}
	}
	d := newDecoder(bytes.NewReader(exceptionFrame("validationException", `{"message":"`+signature+`"}`)), messages.API)
	if d.Next() || fantasy.KindOf(d.Err()) != fantasy.ErrReasoningRejected {
		t.Errorf("mid-stream: %v", d.Err())
	}
}

// TestChunkTrailingGarbage: a chunk payload is one JSON object; bytes after
// it mean the frame is not what it claims to be.
func TestChunkTrailingGarbage(t *testing.T) {
	hs := []hdr{str(":message-type", "event"), str(":event-type", "chunk")}
	for payload, ok := range map[string]bool{
		`{"bytes":"e30="}`:            true,
		`{"bytes":"e30="}  `:          true,
		`{"q":1,"bytes":"e30="}`:      true,
		`{"bytes":"e30="}x`:           false,
		`{"bytes":"e30="}}`:           false,
		`{"bytes":"e30="}{}`:          false,
		`{"q":1,"bytes":"e30="} null`: false,
	} {
		d := newDecoder(bytes.NewReader(frame(hs, []byte(payload))), messages.API)
		if got := d.Next(); got != ok || (d.Err() == nil) != ok {
			t.Errorf("%s: Next %v, err %v, want ok %v", payload, got, d.Err(), ok)
		}
	}
}
