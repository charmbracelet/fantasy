package converse

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"testing"

	"charm.land/fantasy/v2"
)

// FuzzDecodeRequest checks the gateway's read side: whatever DecodeRequest
// accepts re-encodes through the client to valid strict JSON.
func FuzzDecodeRequest(f *testing.F) {
	for _, seed := range []string{
		`{"modelId":"m","messages":[{"role":"user","content":[{"text":"hi"}]}]}`,
		`{"modelId":"m","messages":[{"role":"assistant","content":[{"reasoningContent":{"reasoningText":{"text":"t","signature":"s"}}},{"toolUse":{"toolUseId":"t","name":"f","input":{"a":1}}}]}],"toolConfig":{"tools":[{"toolSpec":{"name":"f","inputSchema":{"json":{}}}}]},"system":[{"text":"s"},{"cachePoint":{"type":"default"}}]}`,
		`{"modelId":"m","messages":[{"role":"user","content":[{"text":"hi"},{"image":{"format":"png","source":{"bytes":"YQ=="}}}]}],"inferenceConfig":{"maxTokens":8,"temperature":0.5},"additionalModelRequestFields":{"x":1},"guardrailConfig":{"g":1}}`,
		`{"modelId":"m","messages":[{"role":"user","content":[{"toolResult":{"toolUseId":"t","status":"error","content":[{"text":"boom"}]}}]}],"toolConfig":{"tools":[{"toolSpec":{"name":"f","inputSchema":{"json":{}}}}]}}`,
		`{`, `null`, `[]`, `{"modelId":"m","messages":[]}`, `{"modelId":"m","messages":[{"role":"user","content":[{"text":""}]}]}`,
		`{"modelId":"m","messages":[{"role":"user","content":[{"text":}]}]}`,
		`{"modelId":"m","messages":[{"role":"user","content":[{"text":"hi"}],"x":1,"x":2}]}`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		req, err := DecodeRequest(body)
		if err != nil {
			return
		}
		wire, err := NewRequest(req, nil)
		if err != nil {
			t.Fatalf("accepted request does not re-encode: %v\ninput %q\nrequest %+v", err, body, req)
		}
		encoded, err := json.Marshal(wire)
		if err != nil {
			t.Fatalf("wire encoding failed: %v\ninput %q", err, body)
		}
		// Default options: duplicate member names are not valid JSON.
		if !jsontext.Value(encoded).IsValid() {
			t.Fatalf("invalid JSON %q from %q", encoded, body)
		}
	})
}

// FuzzRequestReencode checks the gateway fixed point: what DecodeRequest
// accepts re-encodes to strict JSON, and a second decode/encode of that
// output is byte-identical.
func FuzzRequestReencode(f *testing.F) {
	for _, seed := range []string{
		`{"modelId":"m","messages":[{"role":"user","content":[{"text":"hi"}]}]}`,
		`{"modelId":"m","messages":[{"role":"assistant","content":[{"toolUse":{"toolUseId":"t","name":"f","input":{}}}]}],"toolConfig":{"tools":[{"toolSpec":{"name":"f","inputSchema":{"json":{"type":"object"}}}}]},"inferenceConfig":{"maxTokens":10},"system":[{"text":"s"}]}`,
		`{"modelId":"m","messages":[{"role":"assistant","content":[{"reasoningContent":{"redactedContent":"YQ=="}}]}]}`,
		`{"modelId":"m","messages":[{"role":"user","content":[{"text":"hi"},{"cachePoint":{"type":"default"}}]}],"additionalModelRequestFields":{"x":{"a":1}}}`,
		`{"modelId":"m","messages":[{"role":"user","content":[{"document":{"format":"txt","name":"a","source":{"text":"a,b"}}}]}]}`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		req, err := DecodeRequest(body)
		if err != nil {
			return
		}
		once := encodeRequest(t, req)
		if !jsontext.Value(once).IsValid() {
			t.Fatalf("invalid JSON %q from %q", once, body)
		}
		// The encoded body carries no modelId: Converse puts the model in
		// the URL path, so the gateway decodes its own output for the model
		// it already knows.
		again, err := DecodeRequestFor(req.Model, once)
		if err != nil {
			t.Fatalf("gateway cannot re-decode its own output: %v\ninput %q\noutput %q", err, body, once)
		}
		twice := encodeRequest(t, again)
		if !bytes.Equal(once, twice) {
			t.Fatalf("not a fixed point\ninput %q\nonce  %q\ntwice %q", body, once, twice)
		}
	})
}

func encodeRequest(t *testing.T, req *fantasy.Request) []byte {
	t.Helper()
	wire, err := NewRequest(req, nil)
	if err != nil {
		t.Fatalf("accepted request does not re-encode: %v\nrequest %+v", err, req)
	}
	b, err := json.Marshal(wire)
	if err != nil {
		t.Fatalf("wire encoding failed: %v", err)
	}
	return b
}
