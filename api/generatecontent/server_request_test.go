package generatecontent

import (
	"strings"
	"testing"

	"charm.land/fantasy/v2"
)

// TestServerRequestDecode checks what DecodeRequest makes of the members
// it models, and that each decodes back to the same body.
func TestServerRequestDecode(t *testing.T) {
	sig := b64(sigA)
	for name, tc := range map[string]struct {
		body string
		want func(t *testing.T, r *fantasy.Request)
	}{
		"text": {
			`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"systemInstruction":{"parts":[{"text":"be brief"}]},"generationConfig":{"temperature":0.5,"topP":0.9,"topK":40,"maxOutputTokens":100,"stopSequences":["a","b"],"candidateCount":1,"seed":7}}`,
			func(t *testing.T, r *fantasy.Request) {
				if len(r.Messages) != 1 || r.Messages[0].Role != fantasy.RoleUser || r.Messages[0].Text() != "hi" {
					t.Fatalf("messages %+v", r.Messages)
				}
				if len(r.System) != 1 || r.System[0].Text != "be brief" {
					t.Fatalf("system %+v", r.System)
				}
				o := serverOptions(t, r)
				if r.Temperature == nil || *r.Temperature != 0.5 || r.TopP == nil || *r.TopP != 0.9 || r.TopK == nil || *r.TopK != 40 || r.MaxTokens != 100 || strings.Join(r.Stop, ",") != "a,b" {
					t.Fatalf("sampling: %+v %+v %+v %d %v", r.Temperature, r.TopP, r.TopK, r.MaxTokens, r.Stop)
				}
				if len(o.Tools) != 0 || o.CachedContent != "" {
					t.Fatalf("options %+v", o)
				}
				// seed has no carrier: the whole generationConfig stays raw.
				if r.Extra["generationConfig"] == nil || len(r.Extra) != 1 {
					t.Fatalf("a generationConfig with an unmodeled member was not kept raw: %v", r.Extra)
				}
			},
		},
		"parallel calls and results": {
			`{"contents":[{"role":"user","parts":[{"text":"go"}]},{"role":"model","parts":[{"functionCall":{"id":"a","name":"f","args":{"x":1}}},{"functionCall":{"id":"b","name":"g","args":{}}}]},{"role":"user","parts":[{"functionResponse":{"id":"a","name":"f","response":{"output":"ok"}}},{"functionResponse":{"id":"b","name":"g","response":{"error":"bad"}}}]}]}`,
			func(t *testing.T, r *fantasy.Request) {
				if len(r.Messages) != 3 {
					t.Fatalf("messages %d", len(r.Messages))
				}
				calls := r.Messages[1].ToolCalls()
				if len(calls) != 2 || calls[0].ID != "a" || calls[0].Name != "f" || string(calls[0].Input) != `{"x":1}` || calls[1].ID != "b" || calls[1].Name != "g" || string(calls[1].Input) != "{}" {
					t.Fatalf("calls %+v", calls)
				}
				results := r.Messages[2].Parts
				if len(results) != 2 || results[0].Kind != fantasy.PartToolResult || results[0].ToolResult.CallID != "a" || results[0].ToolResult.Name != "f" || results[0].ToolResult.IsError ||
					results[1].ToolResult.IsError != true || results[1].ToolResult.Parts[0].Text != "bad" {
					t.Fatalf("results %+v", results)
				}
			},
		},
		"thoughts and signatures": {
			`{"contents":[{"role":"model","parts":[{"text":"think","thought":true},{"text":"more","thought":true,"thoughtSignature":"` + sig + `"},{"text":"","thoughtSignature":"` + sig + `"},{"functionCall":{"name":"f","args":{}},"thoughtSignature":"` + sig + `"},{"text":"done","thoughtSignature":"` + sig + `"}]}]}`,
			func(t *testing.T, r *fantasy.Request) {
				p := r.Messages[0].Parts
				if len(p) != 7 {
					t.Fatalf("parts %+v", p)
				}
				if p[0].Kind != fantasy.PartReasoning || p[0].Reasoning.Text != "think" || len(p[0].Reasoning.Signature) != 0 {
					t.Errorf("unsigned thought %+v", p[0])
				}
				if p[1].Reasoning.Text != "more" || string(p[1].Reasoning.Signature) != string(sigA) {
					t.Errorf("signed thought %+v", p[1])
				}
				for _, i := range []int{2, 3, 5} {
					if p[i].Kind != fantasy.PartReasoning || p[i].Reasoning.Text != "" || string(p[i].Reasoning.Signature) != string(sigA) {
						t.Errorf("signature-only part %d %+v", i, p[i])
					}
				}
				if p[4].Kind != fantasy.PartToolCall || p[4].ToolCall.Name != "f" {
					t.Errorf("signed call %+v", p[4])
				}
				if p[6].Kind != fantasy.PartText || p[6].Text != "done" {
					t.Errorf("signed text %+v", p[6])
				}
				for i := range p {
					if p[i].Reasoning != nil && !p[i].Reasoning.From(API, "") {
						t.Errorf("part %d producer %q", i, p[i].Reasoning.Producer)
					}
				}
			},
		},
		"files": {
			`{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"image/png","data":"YQ=="}},{"fileData":{"mimeType":"text/plain","fileUri":"gs://b/x"}}]}]}`,
			func(t *testing.T, r *fantasy.Request) {
				p := r.Messages[0].Parts
				if len(p) != 2 || p[0].Kind != fantasy.PartFile || p[0].File.MediaType != "image/png" || string(p[0].File.Data) != "a" || p[1].File.URL != "gs://b/x" {
					t.Fatalf("files %+v", p)
				}
			},
		},
		"provider parts": {
			`{"contents":[{"role":"model","parts":[{"thoughtSignature":"` + sig + `","executableCode":{"language":"PYTHON","code":"1"}}]}]}`,
			func(t *testing.T, r *fantasy.Request) {
				p := r.Messages[0].Parts
				if len(p) != 1 || p[0].Kind != fantasy.PartProvider || p[0].Provider.Type != "executableCode" || !p[0].Provider.From(API, "") || !equalJSON(string(p[0].Provider.Data), `{"thoughtSignature":"`+sig+`","executableCode":{"language":"PYTHON","code":"1"}}`) {
					t.Fatalf("provider %+v", p)
				}
			},
		},
		"tools": {
			`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"functionDeclarations":[{"name":"f","description":"F","parametersJsonSchema":{"type":"object","properties":{"a":{"type":"string"}}}},{"name":"g","parametersJsonSchema":{"type":"object","properties":{"b":{"type":["string","null"]}},"required":["b"]}},{"name":"h","parametersJsonSchema":{"type":"object"},"x":1}]},{"googleSearch":{}},{"urlContext":{}}],"toolConfig":{"functionCallingConfig":{"mode":"ANY","allowedFunctionNames":["f"]}}}`,
			func(t *testing.T, r *fantasy.Request) {
				if len(r.Tools) != 3 || r.Tools[0].Name != "f" || r.Tools[0].Description != "F" || !equalJSON(string(r.Tools[0].Schema), `{"type":"object","properties":{"a":{"type":"string"}}}`) {
					t.Fatalf("tools %+v", r.Tools)
				}
				if !equalJSON(string(r.Tools[1].Schema), `{"type":"object","properties":{"b":{"type":["string","null"]}},"required":["b"]}`) {
					t.Fatalf("legacy schema %s", r.Tools[1].Schema)
				}
				if r.Tools[2].Extra["x"] == nil || string(r.Tools[2].Extra["x"]) != "1" {
					t.Fatalf("declaration member not kept: %v", r.Tools[2].Extra)
				}
				o := serverOptions(t, r)
				if len(o.Tools) != 2 || o.Tools[0].Extra["googleSearch"] == nil || o.Tools[1].Extra["urlContext"] == nil {
					t.Fatalf("built-in tools %+v", o.Tools)
				}
				if r.ToolChoice.Mode != fantasy.ToolNamed || r.ToolChoice.Name != "f" {
					t.Fatalf("tool choice %+v", r.ToolChoice)
				}
				if r.Extra["tools"] != nil {
					t.Fatalf("tools kept raw: %v", r.Extra)
				}
			},
		},
		"thinking config": {
			`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"includeThoughts":true,"thinkingLevel":"LOW"},"responseMimeType":"application/json","responseJsonSchema":{"type":"object"}},"cachedContent":"cachedContents/abc","labels":{"k":"v"},"safetySettings":[{"category":"HARM_SEXUAL","threshold":"BLOCK_NONE"}]}`,
			func(t *testing.T, r *fantasy.Request) {
				o := serverOptions(t, r)
				if o.ThinkingLevel != "LOW" || r.Reasoning == nil || o.CachedContent != "cachedContents/abc" {
					t.Fatalf("options %+v reasoning %+v", o, r.Reasoning)
				}
				if r.Output == nil || !equalJSON(string(r.Output.Schema), `{"type":"object"}`) {
					t.Fatalf("output %+v", r.Output)
				}
				if r.Extra["labels"] == nil || r.Extra["safetySettings"] == nil || len(r.Extra) != 2 {
					t.Fatalf("extra %v", r.Extra)
				}
			},
		},
		"thinking budget": {
			`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"thinkingBudget":128}}}`,
			func(t *testing.T, r *fantasy.Request) {
				o := serverOptions(t, r)
				if o.ThinkingBudget == nil || *o.ThinkingBudget != 128 || r.Reasoning != nil {
					t.Fatalf("options %+v reasoning %+v", o, r.Reasoning)
				}
			},
		},
		"model is not in the body": {
			`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
			func(t *testing.T, r *fantasy.Request) {
				if r.Model != "" {
					t.Fatalf("model %q", r.Model)
				}
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			r, err := DecodeRequest([]byte(tc.body))
			if err != nil {
				t.Fatalf("DecodeRequest: %v", err)
			}
			tc.want(t, r)
			// The round trip a gateway makes: the model from the URL path,
			// then the client's encoder.
			r.Model = "gemini-2.5-flash"
			if !equalJSON(string(encodeWire(t, r)), tc.body) {
				t.Errorf("re-encoded body differs\n got %s\nwant %s", encodeWire(t, r), tc.body)
			}
		})
	}
}

func serverOptions(t *testing.T, r *fantasy.Request) *Options {
	t.Helper()
	o, ok := fantasy.OptionFor[*Options](r)
	if !ok {
		t.Fatalf("no *Options in request")
	}
	return o
}

// TestServerRequestFixedPoint checks bodies whose re-encoding is not the
// recorded bytes: each is re-encoded as given here, and re-decoding that
// output gives the same bytes again.
func TestServerRequestFixedPoint(t *testing.T) {
	for name, tc := range map[string]struct{ body, encoded string }{
		"null scalars leave options unset": {
			`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"temperature":null,"topP":null,"topK":null,"maxOutputTokens":null,"stopSequences":null,"responseMimeType":null,"thinkingConfig":null},"tools":null,"toolConfig":null,"systemInstruction":null,"cachedContent":null,"labels":null}`,
			`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
		},
		"empty text parts carry nothing": {
			`{"contents":[{"role":"user","parts":[{"text":""},{"text":"hi"}]}]}`,
			`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
		},
		"defaults carry nothing": {
			`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"responseMimeType":"text/plain","candidateCount":1,"thinkingConfig":{"includeThoughts":false}},"toolConfig":{"functionCallingConfig":{"mode":"AUTO"}},"systemInstruction":{"role":"user","parts":[{"text":"s"}]}}`,
			`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"systemInstruction":{"parts":[{"text":"s"}]}}`,
		},
		"call without args gets empty args": {
			`{"contents":[{"role":"model","parts":[{"functionCall":{"name":"f"}}]}]}`,
			`{"contents":[{"role":"model","parts":[{"functionCall":{"name":"f","args":{}}}]}]}`,
		},
		"empty function response": {
			`{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"f","response":{}}}]}]}`,
			`{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"f","response":{"output":""}}}]}]}`,
		},
		"declaration without parameters": {
			`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"functionDeclarations":[{"name":"f"}]}]}`,
			`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"functionDeclarations":[{"name":"f","parametersJsonSchema":{"type":"object"}}]}]}`,
		},
		"legacy schema as JSON Schema": {
			`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"functionDeclarations":[{"name":"f","parameters":{"type":"OBJECT","properties":{"a":{"type":"ARRAY","items":{"type":"INTEGER","format":"int32"}}}}}]}],"generationConfig":{"responseMimeType":"application/json","responseSchema":{"type":"OBJECT","properties":{"a":{"type":"STRING"}}}}}`,
			`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"functionDeclarations":[{"name":"f","parametersJsonSchema":{"type":"object","properties":{"a":{"type":"array","items":{"type":"integer","format":"int32"}}}}}]}],"generationConfig":{"responseMimeType":"application/json","responseJsonSchema":{"type":"object","properties":{"a":{"type":"string"}}}}}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			r, err := DecodeRequest([]byte(tc.body))
			if err != nil {
				t.Fatalf("DecodeRequest: %v", err)
			}
			once := encodeWire(t, r)
			if !equalJSON(string(once), tc.encoded) {
				t.Fatalf("re-encoded body differs\n got %s\nwant %s", once, tc.encoded)
			}
			again, err := DecodeRequest(once)
			if err != nil {
				t.Fatalf("cannot re-decode own output: %v\n%s", err, once)
			}
			if twice := encodeWire(t, again); string(twice) != string(once) {
				t.Fatalf("not a fixed point\nonce  %s\ntwice %s", once, twice)
			}
		})
	}
}

// TestServerRequestRaw checks members fantasy cannot model: each stays in
// Request.Extra, whole, and the typed fields still serve consumers.
func TestServerRequestRaw(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		keys []string
	}{
		"unknown top-level members": {
			`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"safetySettings":[],"labels":{"a":1},"x":{"y":[1,2]},"stream":true}`,
			[]string{"safetySettings", "labels", "x", "stream"},
		},
		"include thoughts alone depends on the model family": {
			`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"temperature":0.5,"thinkingConfig":{"includeThoughts":true}}}`,
			[]string{"generationConfig"},
		},
		"include thoughts with thinking off": {
			`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"includeThoughts":true,"thinkingBudget":0}}}`,
			[]string{"generationConfig"},
		},
		"level and budget together": {
			`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"thinkingLevel":"LOW","thinkingBudget":100}}}`,
			[]string{"generationConfig"},
		},
		"json without a schema": {
			`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"responseMimeType":"application/json"}}`,
			[]string{"generationConfig"},
		},
		"schema without json": {
			`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"responseSchema":{"type":"OBJECT"}}}`,
			[]string{"generationConfig"},
		},
		"image output": {
			`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"responseModalities":["IMAGE"],"imageConfig":{"aspectRatio":"1:1"}}}`,
			[]string{"generationConfig"},
		},
		"validated mode": {
			`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"toolConfig":{"functionCallingConfig":{"mode":"VALIDATED"}}}`,
			[]string{"toolConfig"},
		},
		"two allowed names": {
			`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"toolConfig":{"functionCallingConfig":{"mode":"ANY","allowedFunctionNames":["a","b"]}}}`,
			[]string{"toolConfig"},
		},
		"built-in tool ahead of functions": {
			`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"googleSearch":{}},{"functionDeclarations":[{"name":"f"}]}]}`,
			[]string{"tools"},
		},
		"tool holding both": {
			`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"functionDeclarations":[{"name":"f"}],"googleSearch":{}}]}`,
			[]string{"tools"},
		},
		"empty tools": {
			`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[]}`,
			[]string{"tools"},
		},
		"thinking config member": {
			`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"thinkingBudget":1,"x":1}}}`,
			[]string{"generationConfig"},
		},
		"tool config member": {
			`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"toolConfig":{"functionCallingConfig":{"mode":"NONE","x":1}}}`,
			[]string{"toolConfig"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			r, err := DecodeRequest([]byte(tc.body))
			if err != nil {
				t.Fatalf("DecodeRequest: %v", err)
			}
			if len(r.Extra) != len(tc.keys) {
				t.Fatalf("extra %v, want keys %v", r.Extra, tc.keys)
			}
			for _, k := range tc.keys {
				if _, ok := r.Extra[k]; !ok {
					t.Fatalf("member %q not kept in Extra: %v", k, r.Extra)
				}
			}
			once := encodeWire(t, r)
			if !equalJSON(string(once), tc.body) {
				t.Fatalf("raw members did not pass through\n got %s\nwant %s", once, tc.body)
			}
			again, err := DecodeRequest(once)
			if err != nil {
				t.Fatalf("cannot re-decode own output: %v\n%s", err, once)
			}
			if twice := encodeWire(t, again); string(twice) != string(once) {
				t.Fatalf("not a fixed point\nonce  %s\ntwice %s", once, twice)
			}
		})
	}
}

// TestServerRequestReject checks that what fantasy cannot carry is
// refused with ErrInvalidRequest naming the member, never forwarded
// changed.
func TestServerRequestReject(t *testing.T) {
	sig := b64(sigA)
	for name, tc := range map[string]struct{ body, param string }{
		"not an object":              {`[]`, ""},
		"empty contents":             {`{"contents":[]}`, "contents"},
		"null contents":              {`{"contents":null}`, "contents"},
		"no contents":                {`{"systemInstruction":{"parts":[{"text":"s"}]}}`, "contents"},
		"content without parts":      {`{"contents":[{"role":"user"}]}`, "contents[0].parts"},
		"empty parts":                {`{"contents":[{"role":"user","parts":[]}]}`, "contents[0].parts"},
		"content mapping to nothing": {`{"contents":[{"role":"user","parts":[{"text":""}]}]}`, "contents[0]"},
		"unknown role":               {`{"contents":[{"role":"tool","parts":[{"text":"x"}]}]}`, "contents[0].role"},
		"missing role":               {`{"contents":[{"parts":[{"text":"x"}]}]}`, "contents[0].role"},
		"content member":             {`{"contents":[{"role":"user","parts":[{"text":"x"}],"name":"n"}]}`, "contents[0].name"},
		"null part":                  {`{"contents":[{"role":"user","parts":[null]}]}`, "contents[0].parts[0]"},
		"part with no member":        {`{"contents":[{"role":"user","parts":[{}]}]}`, "contents[0].parts[0]"},
		"unknown part in user turn":  {`{"contents":[{"role":"user","parts":[{"executableCode":{"code":"1"}}]}]}`, "contents[0].parts[0]"},
		"text part member":           {`{"contents":[{"role":"user","parts":[{"text":"x","videoMetadata":{}}]}]}`, "contents[0].parts[0].videoMetadata"},
		"text with a call":           {`{"contents":[{"role":"model","parts":[{"text":"LOST","functionCall":{"name":"f","args":{}}}]}]}`, "contents[0].parts[0].text"},
		"text with inline data":      {`{"contents":[{"role":"model","parts":[{"text":"LOST","inlineData":{"mimeType":"a/b","data":"YQ=="}}]}]}`, "contents[0].parts[0].text"},
		"text with file data":        {`{"contents":[{"role":"user","parts":[{"text":"LOST","fileData":{"mimeType":"a/b","fileUri":"u"}}]}]}`, "contents[0].parts[0].text"},
		"text with a response":       {`{"contents":[{"role":"user","parts":[{"text":"LOST","functionResponse":{"name":"f","response":{"output":"x"}}}]}]}`, "contents[0].parts[0].text"},
		"call without name":          {`{"contents":[{"role":"model","parts":[{"functionCall":{"args":{}}}]}]}`, "contents[0].parts[0].functionCall.name"},
		"response without name":      {`{"contents":[{"role":"user","parts":[{"functionResponse":{"response":{"output":"x"}}}]}]}`, "contents[0].parts[0].functionResponse.name"},
		"call in user turn":          {`{"contents":[{"role":"user","parts":[{"functionCall":{"name":"f"}}]}]}`, "contents[0].parts[0].functionCall"},
		"call args not object":       {`{"contents":[{"role":"model","parts":[{"functionCall":{"name":"f","args":[1]}}]}]}`, "contents[0].parts[0].functionCall.args"},
		"call member":                {`{"contents":[{"role":"model","parts":[{"functionCall":{"name":"f","x":1}}]}]}`, "contents[0].parts[0].functionCall.x"},
		"structured result":          {`{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"f","response":{"result":{"a":1}}}}]}]}`, "contents[0].parts[0].functionResponse.response.result"},
		"result output not string":   {`{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"f","response":{"output":{"a":1}}}}]}]}`, "contents[0].parts[0].functionResponse.response.output"},
		"result output and error":    {`{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"f","response":{"output":"a","error":"b"}}}]}]}`, "contents[0].parts[0].functionResponse.response.error"},
		"response member":            {`{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"f","response":{},"willContinue":true}}]}]}`, "contents[0].parts[0].functionResponse.willContinue"},
		"thought in user turn":       {`{"contents":[{"role":"user","parts":[{"text":"t","thought":true}]}]}`, "contents[0].parts[0].thought"},
		"signature on user text":     {`{"contents":[{"role":"user","parts":[{"text":"t","thoughtSignature":"` + sig + `"}]}]}`, "contents[0].parts[0].thoughtSignature"},
		"signature on user file":     {`{"contents":[{"role":"user","parts":[{"fileData":{"mimeType":"a/b","fileUri":"u"},"thoughtSignature":"` + sig + `"}]}]}`, "contents[0].parts[0].thoughtSignature"},
		"signature on result":        {`{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"f","response":{}},"thoughtSignature":"` + sig + `"}]}]}`, "contents[0].parts[0].thoughtSignature"},
		"bad signature":              {`{"contents":[{"role":"model","parts":[{"text":"t","thoughtSignature":"!!"}]}]}`, "contents[0].parts[0].thoughtSignature"},
		"thought on call":            {`{"contents":[{"role":"model","parts":[{"functionCall":{"name":"f"},"thought":true}]}]}`, "contents[0].parts[0].thought"},
		"two data members":           {`{"contents":[{"role":"model","parts":[{"functionCall":{"name":"f"},"inlineData":{"mimeType":"a","data":""}}]}]}`, "contents[0].parts[0]"},
		"inline without mime":        {`{"contents":[{"role":"user","parts":[{"inlineData":{"data":"YQ=="}}]}]}`, "contents[0].parts[0].inlineData.mimeType"},
		"inline without data":        {`{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"a/b"}}]}]}`, "contents[0].parts[0].inlineData.data"},
		"inline bad base64":          {`{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"a/b","data":"!"}}]}]}`, "contents[0].parts[0].inlineData.data"},
		"inline member":              {`{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"a/b","data":"","displayName":"x"}}]}]}`, "contents[0].parts[0].inlineData.displayName"},
		"file without uri":           {`{"contents":[{"role":"user","parts":[{"fileData":{"mimeType":"a/b"}}]}]}`, "contents[0].parts[0].fileData.fileUri"},
		"file without mime":          {`{"contents":[{"role":"user","parts":[{"fileData":{"fileUri":"gs://x"}}]}]}`, "contents[0].parts[0].fileData.mimeType"},
		"system not text":            {`{"contents":[{"role":"user","parts":[{"text":"x"}]}],"systemInstruction":{"parts":[{"inlineData":{"mimeType":"a","data":""}}]}}`, "systemInstruction.parts[0].inlineData"},
		"system role":                {`{"contents":[{"role":"user","parts":[{"text":"x"}]}],"systemInstruction":{"role":"model","parts":[{"text":"s"}]}}`, "systemInstruction.role"},
		"system member":              {`{"contents":[{"role":"user","parts":[{"text":"x"}]}],"systemInstruction":{"parts":[{"text":"s"}],"x":1}}`, "systemInstruction.x"},
		"declaration without name":   {`{"contents":[{"role":"user","parts":[{"text":"x"}]}],"tools":[{"functionDeclarations":[{"description":"d"}]}]}`, "tools[0].functionDeclarations[0].name"},
		"both schema members":        {`{"contents":[{"role":"user","parts":[{"text":"x"}]}],"tools":[{"functionDeclarations":[{"name":"f","parameters":{},"parametersJsonSchema":{}}]}]}`, "tools[0].functionDeclarations[0]"},
		"legacy type":                {`{"contents":[{"role":"user","parts":[{"text":"x"}]}],"tools":[{"functionDeclarations":[{"name":"f","parameters":{"type":"MAP"}}]}]}`, "tools[0].functionDeclarations[0].parameters.type"},
		"legacy exclusive minimum":   {`{"contents":[{"role":"user","parts":[{"text":"x"}]}],"tools":[{"functionDeclarations":[{"name":"f","parameters":{"type":"OBJECT","properties":{"a":{"type":"NUMBER","minimum":1,"exclusiveMinimum":true}}}}]}]}`, "tools[0].functionDeclarations[0].parameters.properties.a.exclusiveMinimum"},
		"schema not object":          {`{"contents":[{"role":"user","parts":[{"text":"x"}]}],"tools":[{"functionDeclarations":[{"name":"f","parametersJsonSchema":"x"}]}]}`, "tools[0].functionDeclarations[0].parametersJsonSchema"},
		"tools not array":            {`{"contents":[{"role":"user","parts":[{"text":"x"}]}],"tools":{"googleSearch":{}}}`, "tools"},
		"tool not object":            {`{"contents":[{"role":"user","parts":[{"text":"x"}]}],"tools":[1]}`, "tools[0]"},
		"tool names not string":      {`{"contents":[{"role":"user","parts":[{"text":"x"}]}],"toolConfig":{"functionCallingConfig":{"mode":"ANY","allowedFunctionNames":[1]}}}`, "toolConfig.functionCallingConfig.allowedFunctionNames[0]"},
		"tool mode":                  {`{"contents":[{"role":"user","parts":[{"text":"x"}]}],"toolConfig":{"functionCallingConfig":{"mode":1}}}`, "toolConfig.functionCallingConfig.mode"},
		"temperature high":           {`{"contents":[{"role":"user","parts":[{"text":"x"}]}],"generationConfig":{"temperature":2.1}}`, "generationConfig.temperature"},
		"temperature negative":       {`{"contents":[{"role":"user","parts":[{"text":"x"}]}],"generationConfig":{"temperature":-0.1}}`, "generationConfig.temperature"},
		"top p":                      {`{"contents":[{"role":"user","parts":[{"text":"x"}]}],"generationConfig":{"topP":1.5}}`, "generationConfig.topP"},
		"top k":                      {`{"contents":[{"role":"user","parts":[{"text":"x"}]}],"generationConfig":{"topK":0}}`, "generationConfig.topK"},
		"max tokens":                 {`{"contents":[{"role":"user","parts":[{"text":"x"}]}],"generationConfig":{"maxOutputTokens":0}}`, "generationConfig.maxOutputTokens"},
		"candidate count":            {`{"contents":[{"role":"user","parts":[{"text":"x"}]}],"generationConfig":{"candidateCount":2}}`, "generationConfig.candidateCount"},
		"candidate count zero":       {`{"contents":[{"role":"user","parts":[{"text":"x"}]}],"generationConfig":{"candidateCount":0}}`, "generationConfig.candidateCount"},
		"stop sequence":              {`{"contents":[{"role":"user","parts":[{"text":"x"}]}],"generationConfig":{"stopSequences":[""]}}`, "generationConfig.stopSequences[0]"},
		"stop sequence type":         {`{"contents":[{"role":"user","parts":[{"text":"x"}]}],"generationConfig":{"stopSequences":[1]}}`, "generationConfig.stopSequences[0]"},
		"thinking budget":            {`{"contents":[{"role":"user","parts":[{"text":"x"}]}],"generationConfig":{"thinkingConfig":{"thinkingBudget":-2}}}`, "generationConfig.thinkingConfig.thinkingBudget"},
		"repeated member name":       {`{"contents":[{"role":"user","parts":[{"text":"x"}]}],"labels":{"a":1,"a":2}}`, "labels"},
		"empty member name":          {`{"contents":[{"role":"user","parts":[{"text":"x"}]}],"":1}`, ""},
		"trailing data":              {`{"contents":[{"role":"user","parts":[{"text":"x"}]}]} {}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := DecodeRequest([]byte(tc.body))
			fe, ok := err.(*fantasy.Error)
			if !ok || fe.Kind != fantasy.ErrInvalidRequest || fe.Param != tc.param {
				t.Fatalf("DecodeRequest error %v, want ErrInvalidRequest at %q", err, tc.param)
			}
		})
	}
}

// TestServerRequestSignatureShapes checks that every way a signature can
// sit in a model turn decodes, replays through the client, and decodes
// again to the same parts: where the client's replay moves a signature
// from a part of its own onto the part it signs, the replay is a fixed
// point of that shape rather than the recorded bytes.
func TestServerRequestSignatureShapes(t *testing.T) {
	sig := b64(sigA)
	for name, parts := range map[string]string{
		"on a call":         `[{"functionCall":{"id":"c","name":"f","args":{"a":1}},"thoughtSignature":"` + sig + `"}]`,
		"on a later call":   `[{"functionCall":{"name":"f","args":{}}},{"functionCall":{"name":"g","args":{}},"thoughtSignature":"` + sig + `"}]`,
		"on text":           `[{"text":"x","thoughtSignature":"` + sig + `"}]`,
		"on empty text":     `[{"text":"","thoughtSignature":"` + sig + `"},{"text":"y"}]`,
		"on a thought":      `[{"text":"t","thought":true,"thoughtSignature":"` + sig + `"}]`,
		"after a thought":   `[{"text":"t","thought":true},{"text":"","thoughtSignature":"` + sig + `"},{"functionCall":{"name":"f"}}]`,
		"on a file":         `[{"inlineData":{"mimeType":"a/b","data":"YQ=="},"thoughtSignature":"` + sig + `"}]`,
		"two in a row":      `[{"text":"","thoughtSignature":"` + sig + `"},{"text":"","thoughtSignature":"` + sig + `"},{"text":"x"}]`,
		"before a provider": `[{"text":"","thoughtSignature":"` + sig + `"},{"executableCode":{"code":"1"}}]`,
		"at the end":        `[{"text":"x"},{"text":"","thoughtSignature":"` + sig + `"}]`,
	} {
		t.Run(name, func(t *testing.T) {
			body := `{"contents":[{"role":"user","parts":[{"text":"hi"}]},{"role":"model","parts":` + parts + `}]}`
			r, err := DecodeRequest([]byte(body))
			if err != nil {
				t.Fatalf("DecodeRequest: %v", err)
			}
			r.Model = "gemini-3-pro-preview"
			once := encodeWire(t, r)
			if !equalJSON(string(once), body) {
				t.Logf("replay differs in shape from the recorded body (pinned)\n got %s\nwant %s", once, body)
			}
			again, err := DecodeRequest(once)
			if err != nil {
				t.Fatalf("cannot re-decode own output: %v\n%s", err, once)
			}
			if !partsEqual(r.Messages, again.Messages) {
				t.Fatalf("replay lost or moved a signature\nfirst  %+v\nsecond %+v", r.Messages, again.Messages)
			}
			if twice := encodeWire(t, again); string(twice) != string(once) {
				t.Fatalf("not a fixed point\nonce  %s\ntwice %s", once, twice)
			}
		})
	}
}

// TestServerRequestTextBesideData checks that text, or an unmodeled
// member, beside a data member is refused rather than forwarded without it
// (the client writes such a part for its data member alone), except for a
// function response in a model turn: that part is kept whole as a provider
// part, so everything in it goes back byte for byte and the body is a
// fixed point.
func TestServerRequestTextBesideData(t *testing.T) {
	for _, part := range []string{
		`{"text":"LOST","functionResponse":{"name":"f","response":{"output":"x"}}}`,
		`{"functionResponse":{"name":"f","response":{"output":"x"}},"text":"LOST"}`,
		`{"functionResponse":{"name":"f","response":{"output":"x"}},"willContinue":true}`,
	} {
		body := `{"contents":[{"role":"user","parts":[{"text":"hi"}]},{"role":"model","parts":[` + part + `]}]}`
		r, err := DecodeRequest([]byte(body))
		if err != nil {
			t.Fatalf("DecodeRequest: %v\n%s", err, body)
		}
		p := r.Messages[1].Parts
		if len(p) != 1 || p[0].Kind != fantasy.PartProvider || p[0].Provider.Type != "functionResponse" {
			t.Fatalf("part %+v", p)
		}
		once := encodeWire(t, r)
		if !equalJSON(string(once), body) {
			t.Fatalf("the text beside the response was not kept\n got %s\nwant %s", once, body)
		}
		again, err := DecodeRequest(once)
		if err != nil {
			t.Fatalf("cannot re-decode own output: %v\n%s", err, once)
		}
		if twice := encodeWire(t, again); string(twice) != string(once) {
			t.Fatalf("not a fixed point\nonce  %s\ntwice %s", once, twice)
		}
	}
}

// partsEqual reports whether two message lists hold the same parts.
func partsEqual(a, b []fantasy.Message) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if len(a[i].Parts) != len(b[i].Parts) || a[i].Role != b[i].Role {
			return false
		}
		for j := range a[i].Parts {
			x, y := &a[i].Parts[j], &b[i].Parts[j]
			if x.Kind != y.Kind || x.Text != y.Text {
				return false
			}
			if (x.Reasoning == nil) != (y.Reasoning == nil) || x.Reasoning != nil && (x.Reasoning.Text != y.Reasoning.Text || string(x.Reasoning.Signature) != string(y.Reasoning.Signature)) {
				return false
			}
			if (x.ToolCall == nil) != (y.ToolCall == nil) || x.ToolCall != nil && (x.ToolCall.ID != y.ToolCall.ID || x.ToolCall.Name != y.ToolCall.Name) {
				return false
			}
		}
	}
	return true
}

// TestServerRequestProducer checks that decoded reasoning and provider
// parts carry this API's producer and replay through NewRequest, whatever
// the model a gateway then sets.
func TestServerRequestProducer(t *testing.T) {
	sig := b64(sigA)
	body := `{"contents":[{"role":"model","parts":[{"text":"t","thought":true,"thoughtSignature":"` + sig + `"},{"executableCode":{"code":"1"}}]}]}`
	r, err := DecodeRequest([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if !r.Messages[0].Parts[0].Reasoning.From(API, "") || !r.Messages[0].Parts[1].Provider.From(API, "") {
		t.Fatalf("producers %q %q", r.Messages[0].Parts[0].Reasoning.Producer, r.Messages[0].Parts[1].Provider.Producer)
	}
	r.Model = "gemini-3-pro-preview"
	w, err := NewRequest(r, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(w.Contents[0].Parts) != 2 || len(w.Contents[0].Parts[0].ThoughtSignature) != len(sigA) {
		t.Fatalf("replay %+v", w.Contents)
	}
}
