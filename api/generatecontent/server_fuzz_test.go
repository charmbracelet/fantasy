package generatecontent

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"testing"

	"charm.land/fantasy/v2/internal/cassette"
)

// FuzzDecodeRequest checks that DecodeRequest never panics and that whatever
// it accepts re-encodes through the package's own NewRequest to strict JSON.
func FuzzDecodeRequest(f *testing.F) {
	for _, seed := range []string{
		`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
		`{"contents":[{"role":"user","parts":[{"text":"hi"}]},{"role":"model","parts":[{"functionCall":{"name":"f","args":{"a":1}}}]},{"role":"user","parts":[{"functionResponse":{"name":"f","response":{"ok":true}}}]}],"tools":[{"functionDeclarations":[{"name":"f","parametersJsonSchema":{"type":"object"}}]}],"systemInstruction":{"parts":[{"text":"be brief"}]},"generationConfig":{"maxOutputTokens":100,"temperature":0.5}}`,
		`{"contents":[{"role":"model","parts":[{"text":"t","thought":true,"thoughtSignature":"sig"}]}],"generationConfig":{"thinkingConfig":{"thinkingBudget":100}}}`,
		`{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"image/png","data":"YQ=="}}]}]}`,
		`{"contents":[{"role":"user","parts":[{"text":"a"},"bad",null]}]}`,
		`{"contents":null}`,
		`{`, `null`, `[]`, `{}`, `{"contents":[]}`,
		`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"013":{"a":{"0":[1]}},0:0}`,
		`{"contents":[{"role":"user","parts":[{"text":"a"}]}],"contents":[{"role":"user","parts":[{"text":"b"}]}]}`,
		`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"functionDeclarations":[{"name":"f","parameters":{"a":1,"a":2}}]}]}`,
		`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"temperature":null,"topP":null,"maxOutputTokens":null}}`,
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
			t.Fatalf("accepted request does not re-encode: %v\ninput %q", err, body)
		}
		encoded, err := json.Marshal(wire)
		if err != nil {
			t.Fatalf("wire encoding failed: %v\ninput %q", err, body)
		}
		if !jsontext.Value(encoded).IsValid() {
			t.Fatalf("invalid JSON %q from %q", encoded, body)
		}
	})
}

// FuzzRequestReencode checks the gateway fixed point: whatever DecodeRequest
// accepts re-encodes, and a second decode/encode of that output is
// byte-identical.
func FuzzRequestReencode(f *testing.F) {
	for _, seed := range []string{
		`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"systemInstruction":{"parts":[{"text":"s"}]},"generationConfig":{"maxOutputTokens":16},"unknown":[1,{"a":2}]}`,
		`{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"image/png","data":"YQ=="}}]},{"role":"model","parts":[{"functionCall":{"id":"c","name":"f","args":{"a":1}}}]},{"role":"user","parts":[{"functionResponse":{"id":"c","name":"f","response":{"ok":true}}}]}],"tools":[{"functionDeclarations":[{"name":"f","parametersJsonSchema":{"type":"object"}}]},{"googleSearch":{}}],"toolConfig":{"functionCallingConfig":{"mode":"AUTO"}},"generationConfig":{"stopSequences":["x"]}}`,
		`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"temperature":null,"topP":null},"labels":{"a":"b"},"safetySettings":[{"category":"HARM_CATEGORY_HARASSMENT","threshold":"OFF"}]}`,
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
			t.Fatalf("re-encode: %v\ninput %q", err, body)
		}
		once, err := json.Marshal(wire)
		if err != nil {
			t.Fatalf("wire encoding failed: %v\ninput %q", err, body)
		}
		again, err := DecodeRequest(once)
		if err != nil {
			t.Fatalf("gateway cannot re-decode its own output: %v\ninput %q\noutput %q", err, body, once)
		}
		wire2, err := NewRequest(again, nil)
		if err != nil {
			t.Fatalf("second re-encode: %v\ninput %q", err, once)
		}
		twice, err := json.Marshal(wire2)
		if err != nil {
			t.Fatalf("second wire encoding failed: %v\ninput %q", err, once)
		}
		for _, d := range cassette.BodyDiff(once, twice) {
			t.Errorf("not a fixed point: %s\nonce %q\ntwice %q", d, once, twice)
		}
	})
}
