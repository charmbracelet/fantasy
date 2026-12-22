package generatecontent

import (
	"bytes"
	"charm.land/fantasy/v2/internal/jsonref"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"path/filepath"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/cassette"
	"charm.land/fantasy/v2/sse"
)

// Reflective twins of the wire types without their hand-written methods,
// so encoding/json/v2 is the oracle for the hand-written code.
type (
	refPart struct {
		Text             string                    `json:"text,omitzero"`
		Thought          bool                      `json:"thought,omitzero"`
		ThoughtSignature []byte                    `json:"thoughtSignature,omitzero"`
		InlineData       *Blob                     `json:"inlineData,omitzero"`
		FileData         *FileData                 `json:"fileData,omitzero"`
		FunctionCall     *FunctionCall             `json:"functionCall,omitzero"`
		FunctionResponse *FunctionResponse         `json:"functionResponse,omitzero"`
		Extra            map[string]jsontext.Value `json:",embed"`
	}
	refContent struct {
		Role  string    `json:"role,omitzero"`
		Parts []refPart `json:"parts,omitempty"`
	}
	refCandidate struct {
		Content       refContent                `json:"content,omitzero"`
		FinishReason  string                    `json:"finishReason,omitzero"`
		FinishMessage string                    `json:"finishMessage,omitzero"`
		Index         int                       `json:"index,omitzero"`
		Extra         map[string]jsontext.Value `json:",embed"`
	}
	refResponse struct {
		Candidates     []refCandidate `json:"candidates,omitempty"`
		PromptFeedback PromptFeedback `json:"promptFeedback,omitzero"`
		UsageMetadata  UsageMetadata  `json:"usageMetadata,omitzero"`
		ModelVersion   string         `json:"modelVersion,omitzero"`
		ResponseID     string         `json:"responseId,omitzero"`
		Error          *struct {
			Code    int              `json:"code,omitzero"`
			Message string           `json:"message,omitzero"`
			Status  string           `json:"status,omitzero"`
			Details []jsontext.Value `json:"details,omitempty"`
		} `json:"error,omitzero"`
		Extra map[string]jsontext.Value `json:",embed"`
	}
	refRequest struct {
		Contents          []refContent              `json:"contents,omitempty"`
		SystemInstruction *refContent               `json:"systemInstruction,omitzero"`
		Tools             []Tool                    `json:"tools,omitzero"`
		ToolConfig        *ToolConfig               `json:"toolConfig,omitzero"`
		GenerationConfig  *GenerationConfig         `json:"generationConfig,omitzero"`
		CachedContent     string                    `json:"cachedContent,omitzero"`
		Extra             map[string]jsontext.Value `json:",embed"`
	}
)

// canon marshals v deterministically and canonicalizes it, dropping
// empty strings, arrays and objects, so values equal on the wire compare equal
// however they were spelled (omitzero keeps [] that Encode leaves out).
func canon(t *testing.T, v any) string {
	b, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		t.Fatal(err)
	}
	var g any
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	var drop func(any) bool
	drop = func(v any) bool {
		switch v := v.(type) {
		case map[string]any:
			for k, x := range v {
				if drop(x) {
					delete(v, k)
				}
			}
			return len(v) == 0
		case []any:
			for _, x := range v {
				drop(x)
			}
			return len(v) == 0
		case string:
			return v == "" // proto JSON: "" is the default, same as absent
		}
		return false
	}
	drop(g)
	b, _ = json.Marshal(g, json.Deterministic(true))
	return string(b)
}

func toRef(r *Response) refResponse {
	g := refResponse{PromptFeedback: r.PromptFeedback, UsageMetadata: r.UsageMetadata,
		ModelVersion: r.ModelVersion, ResponseID: r.ResponseID, Extra: r.Extra}
	if e := r.Error; e != nil {
		g.Error = &struct {
			Code    int              `json:"code,omitzero"`
			Message string           `json:"message,omitzero"`
			Status  string           `json:"status,omitzero"`
			Details []jsontext.Value `json:"details,omitempty"`
		}{e.Code, e.Message, e.Status, e.Details}
	}
	for _, c := range r.Candidates {
		rc := refCandidate{FinishReason: c.FinishReason, FinishMessage: c.FinishMessage, Index: c.Index, Extra: c.Extra}
		rc.Content.Role = c.Content.Role
		for _, p := range c.Content.Parts {
			rc.Content.Parts = append(rc.Content.Parts, refPart{p.Text, p.Thought, p.ThoughtSignature, p.InlineData, p.FileData, p.FunctionCall, p.FunctionResponse, p.Extra})
		}
		g.Candidates = append(g.Candidates, rc)
	}
	return g
}

func responseSeeds(f *testing.F, stream bool) {
	for _, path := range v1Cassettes(f) {
		is, _ := cassette.Load(path)
		for i := range is {
			body := is[i].ResponseBody()
			switch {
			case stream && is[i].IsStream():
				f.Add(body)
			case !stream && is[i].IsStream():
				for line := range strings.SplitSeq(string(body), "\n") {
					if d, ok := strings.CutPrefix(strings.TrimSpace(line), "data: "); ok {
						f.Add([]byte(d))
					}
				}
			case !stream:
				f.Add(body)
			}
		}
	}
	for _, s := range []string{
		`{"candidates":[{"content":{"parts":[{"executableCode":{"code":"x"},"thoughtSignature":"AQI="},{"functionResponse":{"name":"f","response":{"a":1},"willContinue":true}},{"inlineData":{"mimeType":"image/png","data":""}},{"fileData":{"fileUri":"gs://x"}},null]},"index":1,"safetyRatings":[]}],"promptFeedback":{"blockReason":"SAFETY","safetyRatings":null}}`,
		`{"candidates":[{"content":{"parts":[{"text":null,"thought":null,"thoughtSignature":null,"functionCall":null,"x":null}]}}],"candidates":null}`,
		`{"error":{"code":429,"message":"m","status":"RESOURCE_EXHAUSTED","details":[{"@type":"t","retryDelay":"3s"}]}}`,
		`{"usageMetadata":{"promptTokenCount":1,"cachedContentTokenCount":2,"candidatesTokenCount":3,"toolUsePromptTokenCount":4,"thoughtsTokenCount":5,"totalTokenCount":15,"promptTokensDetails":[{"modality":"TEXT","tokenCount":1}]}}`,
	} {
		if stream {
			s = sseBody(s)
		}
		f.Add([]byte(s))
	}
}

// FuzzResponse checks the hand decoder against reflective decoding, in
// whole-reply mode and, for the members it keeps, in stream mode.
func FuzzResponse(f *testing.F) {
	responseSeeds(f, false)
	f.Fuzz(func(t *testing.T, data []byte) {
		var ref refResponse
		var got Response
		var dec chunkDecoder
		if refErr := json.Unmarshal(data, &ref); refErr != nil {
			// Both directions: what the reference rejects, the hand
			// decoder rejects too. The documented leniencies are URL-safe
			// base64 (signatures and blobs) and, in stream mode, duplicate
			// names; each is excused only when it is the reference's
			// reason to reject.
			gotErr := json.Unmarshal(data, &got)
			var r Response
			streamErr := dec.decode(data, &r)
			if streamErr == nil {
				streamErr = new(usageDecoder).parse(r.usageRaw) // usage is checked after the chunk
			}
			base64 := strings.Contains(refErr.Error(), "base64")
			var dup refResponse
			dupOK := json.Unmarshal(data, &dup, jsontext.AllowDuplicateNames(true)) == nil
			if (gotErr == nil && !base64) || (streamErr == nil && !base64 && !dupOK) {
				// One documented leniency beyond the two above: an integer
				// field also takes a whole number written as a float or
				// with an exponent, because proxies send those. Rewriting
				// must satisfy the reference and change nothing read.
				norm, nerr := jsonref.WholeNumbers(data)
				if nerr != nil {
					t.Fatalf("reference rejects (%v), hand decoder accepts, and no whole-number reading explains it: %v\n%s", refErr, nerr, data)
				}
				var wref refResponse
				if werr := json.Unmarshal(norm, &wref); werr != nil {
					t.Fatalf("reference still rejects the whole-number form (%v): %v\n%s -> %s", werr, refErr, data, norm)
				}
				var w Response
				var wd chunkDecoder
				if derr := wd.decode(norm, &w); derr != nil {
					t.Fatalf("hand decoder accepted %s but not its whole-number form %s: %v", data, norm, derr)
				}
				if gotErr == nil {
					var before, after Response
					if json.Unmarshal(data, &before) != nil || json.Unmarshal(norm, &after) != nil {
						t.Fatalf("unmarshal disagreed between %s and %s", data, norm)
					}
					if canon(t, toRef(&before)) != canon(t, toRef(&after)) {
						t.Fatalf("rewriting number spellings changed the result:\n%s\n%s", data, norm)
					}
				}
			}
			return
		}
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatalf("reflective ok, hand decoder failed: %v\n%s", err, data)
		}
		if a, b := canon(t, toRef(&got)), canon(t, ref); a != b {
			t.Fatalf("mismatch on %s\nhand %s\nref  %s", data, a, b)
		}
		// Stream mode, twice over one reused Response, keeps the same
		// candidates, usage and feedback reason.
		var r Response
		for range 2 {
			if err := dec.decode(data, &r); err != nil {
				t.Fatalf("stream decode: %v", err)
			}
		}
		var ud usageDecoder
		err := ud.parse(r.usageRaw)
		u := ud.u
		if err != nil {
			t.Fatalf("usage %s: %v", r.usageRaw, err)
		}
		r.UsageMetadata = u
		want := toRef(&got)
		for i := range want.Candidates {
			want.Candidates[i].Extra = nil
		}
		want.Extra, want.PromptFeedback.Extra = nil, nil
		if a, b := canon(t, toRef(&r)), canon(t, want); a != b {
			t.Fatalf("stream mismatch on %s\nhand %s\nref  %s", data, a, b)
		}
	})
}

// FuzzEncode checks that Encode writes what reflective decoding reads
// back as the request it was given, and that json.Marshal agrees.
func FuzzEncode(f *testing.F) {
	for _, path := range v1Cassettes(f) {
		is, _ := cassette.Load(path)
		for i := range is {
			f.Add([]byte(is[i].Request.Body))
		}
	}
	f.Add([]byte(`{"contents":[{"role":"model","parts":[{"text":""},{"thoughtSignature":"AQI=","functionCall":{"name":"f"}},{"functionResponse":{"name":"f","response":null}},{"x":[1],"text":"<&>"}]}],"tools":[{"googleSearch":{}}],"generationConfig":{"seed":1,"temperature":0.5,"thinkingConfig":{"thinkingBudget":0}},"safetySettings":[]}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		var in refRequest
		if json.Unmarshal(data, &in) != nil {
			return
		}
		var r Request
		if err := json.Unmarshal(data, &r); err != nil {
			t.Fatalf("reflective ok, request decode failed: %v", err)
		}
		body, release, err := encode(&r, nil)
		if err != nil {
			return // invalid raw values or NaN are rejected, not mangled
		}
		defer release()
		if b, err := json.Marshal(&r); err != nil || !bytes.Equal(b, body) {
			t.Fatalf("json.Marshal differs: %s\n%s (%v)", b, body, err)
		}
		var out refRequest
		if err := json.Unmarshal(body, &out); err != nil {
			if bytes.Contains(body, []byte(SkipSignature)) {
				return // the placeholder is URL-safe base64, which v2 rejects
			}
			t.Fatalf("output does not decode: %v\n%s", err, body)
		}
		// Encode always writes a part's text and a response's object.
		norm := func(cs []refContent) {
			for i := range cs {
				for j := range cs[i].Parts {
					if p := &cs[i].Parts[j]; p.FunctionResponse != nil && len(p.FunctionResponse.Response) == 0 {
						p.FunctionResponse.Response = jsontext.Value(`{"output":""}`)
					}
				}
			}
		}
		norm(in.Contents)
		if in.SystemInstruction != nil {
			norm([]refContent{*in.SystemInstruction})
		}
		if a, b := canon(t, out), canon(t, in); a != b {
			t.Fatalf("round trip of %s\n got %s\nwant %s", data, a, b)
		}
	})
}

// FuzzStream checks the stream contract on arbitrary bodies.
func FuzzStream(f *testing.F) {
	responseSeeds(f, true)
	f.Fuzz(func(t *testing.T, body []byte) {
		s := newStream("m", nil, false)
		var evs []fantasy.Event
		var err error
		s.run(sse.NewReader(bytes.NewReader(body)), func(e fantasy.Event, e2 error) bool {
			if err != nil {
				t.Fatal("yield after error")
			}
			if e2 != nil {
				err = e2
				return false
			}
			evs = append(evs, e)
			return true
		})
		checkContract(t, evs, err)
		if err == nil && len(evs) == 0 {
			t.Fatal("no events and no error")
		}
	})
}

// FuzzSanitize checks that sanitize only ever drops required names, and
// only those whose property is nullable.
func FuzzSanitize(f *testing.F) {
	f.Add([]byte(`{"properties":{"a":{"anyOf":[{"$ref":"#/$defs/A"},{"type":"null"}]}},"required":["a","b"],"$defs":{"A":{"required":["a"],"properties":{"a":{"anyOf":[{"type":"null"},{"$ref":"#/$defs/A"}]}}}}}`))
	f.Fuzz(func(t *testing.T, in []byte) {
		out := sanitize(in)
		if bytes.Equal(out, in) {
			return
		}
		if !jsontext.Value(out).IsValid() {
			t.Fatalf("invalid output %s", out)
		}
		strip := func(b []byte) string {
			var v any
			if err := json.Unmarshal(b, &v); err != nil {
				t.Fatalf("%s: %v", b, err)
			}
			var walk func(any)
			walk = func(v any) {
				switch v := v.(type) {
				case map[string]any:
					delete(v, "required")
					for _, x := range v {
						walk(x)
					}
				case []any:
					for _, x := range v {
						walk(x)
					}
				}
			}
			walk(v)
			return canon(t, v)
		}
		if strip(in) != strip(out) {
			t.Fatalf("changed more than required:\n%s\n%s", in, out)
		}
		if again := sanitize(out); !bytes.Equal(again, out) {
			t.Fatalf("not idempotent: %s", again)
		}
	})
}

func TestV1RequestsDecode(t *testing.T) {
	// Every recorded request body decodes into Request and re-encodes to
	// the same JSON, apart from v1's OpenAPI "parameters", kept verbatim.
	for _, path := range v1Cassettes(t) {
		is, _ := cassette.Load(path)
		for i := range is {
			var r Request
			if err := json.Unmarshal([]byte(is[i].Request.Body), &r); err != nil {
				t.Fatalf("%s: %v", filepath.Base(path), err)
			}
			body, release, err := encode(&r, nil)
			if err != nil {
				t.Fatal(err)
			}
			var a, b any
			json.Unmarshal(body, &a)
			json.Unmarshal([]byte(is[i].Request.Body), &b)
			if canon(t, a) != canon(t, b) {
				t.Errorf("%s %d:\n got %s\nwant %s", path, i, body, is[i].Request.Body)
			}
			release()
		}
	}
}
