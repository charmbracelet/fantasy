package generatecontent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"iter"
	"net/http"
	"slices"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/sse"
	"charm.land/fantasy/v2/transport"
)

// checked wraps m so every stream is checked against the stream contract.
func checked(t *testing.T, m fantasy.Model) fantasy.Model {
	return fantasy.ModelFunc(func(ctx context.Context, req *fantasy.Request) iter.Seq2[fantasy.Event, error] {
		return func(yield func(fantasy.Event, error) bool) {
			var evs []fantasy.Event
			var err error
			for ev, e := range m.Stream(ctx, req) {
				if e != nil {
					err = e
				} else {
					evs = append(evs, ev)
				}
				if !yield(ev, e) {
					return
				}
			}
			checkContract(t, evs, err)
		}
	})
}

func checkContract(t *testing.T, evs []fantasy.Event, err error) {
	t.Helper()
	if err != nil {
		if _, ok := err.(*fantasy.Error); !ok {
			t.Fatalf("untyped error %T %v", err, err)
		}
	}
	open := map[int]fantasy.PartKind{}
	deltas := map[int]string{}
	next, started, finished := 0, false, false
	for _, e := range evs {
		if finished {
			t.Fatal("event after finish")
		}
		if e.Kind == fantasy.EventKeepalive {
			continue
		}
		if !started && (e.Kind != fantasy.EventStart || e.Info == nil) {
			t.Fatalf("first event %v", e.Kind)
		}
		switch e.Kind {
		case fantasy.EventStart:
			if started {
				t.Fatal("second start")
			}
			started = true
		case fantasy.EventPartStart:
			if e.Index != next || e.Part == nil {
				t.Fatalf("index %d, want %d", e.Index, next)
			}
			if e.Part.Kind == fantasy.PartToolCall && (e.Part.ToolCall == nil || e.Part.ToolCall.ID == "" || e.Part.ToolCall.Name == "") {
				t.Fatalf("tool call start without id and name: %+v", e.Part.ToolCall)
			}
			next++
			open[e.Index] = e.Part.Kind
		case fantasy.EventTextDelta, fantasy.EventReasoningDelta, fantasy.EventToolInputDelta:
			if _, ok := open[e.Index]; !ok {
				t.Fatalf("delta for closed part %d", e.Index)
			}
			deltas[e.Index] += e.Delta
		case fantasy.EventPartEnd:
			k, ok := open[e.Index]
			if !ok || e.Part == nil || k != e.Part.Kind {
				t.Fatalf("end for part %d not open", e.Index)
			}
			delete(open, e.Index)
			switch p := e.Part; p.Kind {
			case fantasy.PartText:
				if p.Text != deltas[e.Index] {
					t.Fatalf("text %q, deltas %q", p.Text, deltas[e.Index])
				}
			case fantasy.PartReasoning:
				if p.Reasoning == nil || p.Reasoning.Text != deltas[e.Index] {
					t.Fatalf("reasoning %+v, deltas %q", p.Reasoning, deltas[e.Index])
				}
			case fantasy.PartToolCall:
				if !p.ToolCall.Input.IsValid() || (!p.ToolCall.Invalid && string(p.ToolCall.Input) != deltas[e.Index]) {
					t.Fatalf("tool input %s, deltas %s", p.ToolCall.Input, deltas[e.Index])
				}
			}
		case fantasy.EventFinish:
			finished = true
			if len(open) > 0 {
				t.Fatalf("finish with open parts %v", open)
			}
		}
	}
	if finished == (err != nil) {
		t.Fatalf("finished=%v err=%v", finished, err)
	}
}

func sseBody(chunks ...string) string {
	var b strings.Builder
	for _, c := range chunks {
		b.WriteString("data: " + c + "\r\n\r\n")
	}
	return b.String()
}

// server answers with status and body, recording the request.
type server struct {
	status int
	ctype  string
	body   string
	header http.Header
	req    *http.Request
	sent   []byte
}

func (s *server) RoundTrip(r *http.Request) (*http.Response, error) {
	s.req = r
	s.sent, _ = io.ReadAll(r.Body)
	r.Body.Close()
	h := http.Header{"Content-Type": {s.ctype}}
	for k, v := range s.header {
		h[k] = v
	}
	if s.ctype == "" {
		h.Set("Content-Type", "text/event-stream")
	}
	return &http.Response{StatusCode: s.status, Header: h, Body: io.NopCloser(strings.NewReader(s.body)), Request: r}, nil
}

func client(t *testing.T, s *server) fantasy.Model {
	if s.status == 0 {
		s.status = 200
	}
	c := New("secret")
	c.Transport.HTTP = &http.Client{Transport: s}
	return checked(t, c)
}

func generate(t *testing.T, m fantasy.Model, req *fantasy.Request) (*fantasy.Response, error) {
	if req == nil {
		req = &fantasy.Request{Model: "gemini-x", Messages: []fantasy.Message{fantasy.User("hi")}}
	}
	return fantasy.Generate(t.Context(), m, req)
}

var sigA = []byte{0x12, 0xff, 0x00, 0xc3, 0x28}

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func TestStreamSignaturePlacement(t *testing.T) {
	sig := b64(sigA)
	s := &server{body: sseBody(
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"plan ","thought":true}]}}],"modelVersion":"gemini-x-001","responseId":"r1"}`,
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"more","thought":true}]}}],"modelVersion":"gemini-x-001","responseId":"r1"}`,
		`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"add","args":{"a":1}},"thoughtSignature":"`+sig+`"},{"functionCall":{"id":"c2","name":"add","args":{"a":2}}}]}}]}`,
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"Hel"}]}}]}`,
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"lo"}]}}]}`,
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"","thoughtSignature":"`+sig+`"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"cachedContentTokenCount":4,"candidatesTokenCount":5,"thoughtsTokenCount":7,"totalTokenCount":22}}`,
	)}
	r, err := generate(t, client(t, s), nil)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, p := range r.Message.Parts {
		k := p.Kind.String()
		if p.Kind == fantasy.PartReasoning {
			k += "(" + p.Reasoning.Text + "|" + b64(p.Reasoning.Signature) + ")"
		}
		if p.Kind == fantasy.PartText {
			k += "(" + p.Text + ")"
		}
		kinds = append(kinds, k)
	}
	want := []string{"reasoning(plan more|)", "reasoning(|" + sig + ")", "tool_call", "tool_call", "text(Hello)", "reasoning(|" + sig + ")"}
	if strings.Join(kinds, " ") != strings.Join(want, " ") {
		t.Fatalf("parts\n got %v\nwant %v", kinds, want)
	}
	if r.Finish != fantasy.FinishToolCalls || r.Info.Model != "gemini-x-001" || r.Info.ID != "r1" {
		t.Errorf("finish %v info %+v", r.Finish, r.Info)
	}
	if u := (fantasy.Usage{InputTokens: 10, CacheReadTokens: 4, OutputTokens: 12, ReasoningTokens: 7}); r.Usage != u {
		t.Errorf("usage %+v", r.Usage)
	}
	if c := r.Message.ToolCalls(); c[0].ID == "" || c[1].ID != "c2" || string(c[0].Input) != `{"a":1}` {
		t.Errorf("calls %+v", c)
	}

	// Replay: every signature goes back on the part it came on, and the
	// thought summary as a thought part.
	req := fantasy.Request{Model: "gemini-x", Messages: []fantasy.Message{fantasy.User("hi"), r.Message,
		{Role: fantasy.RoleTool, Parts: []fantasy.Part{
			fantasy.ToolResultPart(fantasy.ToolResult{CallID: r.Message.ToolCalls()[0].ID, Parts: []fantasy.Part{fantasy.TextPart("3")}}),
			fantasy.ToolResultPart(fantasy.ToolResult{CallID: "c2", Name: "add", IsError: true, Parts: []fantasy.Part{fantasy.TextPart("bad")}}),
		}}}}
	w, err := NewRequest(&req, nil)
	if err != nil {
		t.Fatal(err)
	}
	body, release, err := encode(w, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	var got struct {
		Contents []struct {
			Role  string           `json:"role"`
			Parts []jsontext.Value `json:"parts"`
		} `json:"contents"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	var parts []string
	for _, p := range got.Contents[1].Parts {
		parts = append(parts, string(p))
	}
	callID := r.Message.ToolCalls()[0].ID
	wantParts := []string{
		`{"text":"plan more","thought":true}`,
		`{"thoughtSignature":"` + sig + `","functionCall":{"id":"` + callID + `","name":"add","args":{"a":1}}}`,
		`{"functionCall":{"id":"c2","name":"add","args":{"a":2}}}`,
		`{"text":"Hello"}`,
		`{"text":"","thoughtSignature":"` + sig + `"}`,
	}
	if strings.Join(parts, "\n") != strings.Join(wantParts, "\n") {
		t.Fatalf("replayed\n%s\nwant\n%s", strings.Join(parts, "\n"), strings.Join(wantParts, "\n"))
	}
	if r := string(got.Contents[2].Parts[0]); r != `{"functionResponse":{"id":"`+callID+`","name":"add","response":{"output":"3"}}}` {
		t.Errorf("result %s", r)
	}
	if r := string(got.Contents[2].Parts[1]); r != `{"functionResponse":{"id":"c2","name":"add","response":{"error":"bad"}}}` {
		t.Errorf("error result %s", r)
	}
}

func TestReplayForeignCallsGetSkipSignature(t *testing.T) {
	call := func(id string) fantasy.Part {
		return fantasy.ToolCallPart(fantasy.ToolCall{ID: id, Name: "f", Input: jsontext.Value(`{}`)})
	}
	result := func(id string) fantasy.Message {
		return fantasy.Message{Role: fantasy.RoleTool, Parts: []fantasy.Part{fantasy.ToolResultPart(fantasy.ToolResult{CallID: id, Name: "f"})}}
	}
	foreign := fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Signature: []byte("anthropic"), Producer: "messages:claude"}}
	msgs := []fantasy.Message{
		fantasy.User("old turn"),
		{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{call("o1")}}, result("o1"),
		fantasy.User("new turn"),
		{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{foreign, call("a"), call("b")}}, result("a"),
		{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{call("c")}}, result("c"),
	}
	signed := "o1= a=" + SkipSignature + " b= c=" + SkipSignature
	for model, want := range map[string]string{
		"gemini-3":                 signed,
		"gemini-flash-lite-latest": signed, // -latest aliases are Gemini 3
		"gemini-2.5-flash":         "o1= a= b= c=",
		"gemma-3-27b-it":           "o1= a= b= c=",
	} {
		w, err := NewRequest(&fantasy.Request{Model: model, Messages: msgs}, nil)
		if err != nil {
			t.Fatal(err)
		}
		var sigs []string
		for _, c := range w.Contents {
			for _, p := range c.Parts {
				if p.FunctionCall != nil {
					pj, _ := p.json()
					var w struct {
						Sig string `json:"thoughtSignature"`
					}
					json.Unmarshal(pj, &w)
					sigs = append(sigs, p.FunctionCall.ID+"="+w.Sig)
				}
			}
		}
		if got := strings.Join(sigs, " "); got != want {
			t.Errorf("%s: got %s\nwant %s", model, got, want)
		}
	}
}

func TestStreamErrors(t *testing.T) {
	for _, tc := range []struct {
		name   string
		s      server
		kind   fantasy.ErrorKind
		output bool // the error comes after EventStart
	}{
		{"auth", server{status: 400, ctype: "application/json", body: `{"error":{"code":400,"message":"API key not valid. Please pass a valid API key.","status":"INVALID_ARGUMENT","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"API_KEY_INVALID"}]}}`}, fantasy.ErrAuth, false},
		{"not found", server{status: 404, ctype: "application/json", body: `{"error":{"code":404,"message":"models/x is not found","status":"NOT_FOUND"}}`}, fantasy.ErrNotFound, false},
		{"rate", server{status: 429, ctype: "application/json", body: `{"error":{"code":429,"message":"You exceeded your current quota","status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.QuotaFailure","violations":[{"quotaId":"GenerateRequestsPerMinutePerProjectPerModel"}]},{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"37s"}]}}`}, fantasy.ErrRateLimit, false},
		{"quota", server{status: 429, ctype: "application/json", body: `{"error":{"code":429,"message":"You exceeded your current quota","status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.QuotaFailure","violations":[{"quotaId":"GenerateRequestsPerDayPerProjectPerModel-FreeTier"}]}]}}`}, fantasy.ErrQuota, false},
		{"overflow", server{status: 400, ctype: "application/json", body: `{"error":{"code":400,"message":"The input token count (1200000) exceeds the maximum number of tokens allowed (1048576).","status":"INVALID_ARGUMENT"}}`}, fantasy.ErrContextOverflow, false},
		{"signature", server{status: 400, ctype: "application/json", body: `{"error":{"code":400,"message":"Function call is missing a thought_signature in functionCall parts.","status":"INVALID_ARGUMENT"}}`}, fantasy.ErrReasoningRejected, false},
		{"overloaded", server{status: 503, ctype: "application/json", body: `{"error":{"code":503,"message":"The model is overloaded.","status":"UNAVAILABLE"}}`}, fantasy.ErrOverloaded, false},
		{"content filter", server{status: 400, ctype: "application/json", body: `{"error":{"code":400,"message":"The request was blocked by safety filters.","status":"FAILED_PRECONDITION"}}`}, fantasy.ErrContentFilter, false},
		{"cancelled", server{status: 499, ctype: "application/json", body: `{"error":{"code":499,"message":"The client cancelled the request before it completed.","status":"CANCELLED"}}`}, fantasy.ErrCanceled, false},
		{"cancelled mid-stream", server{body: sseBody(`{"candidates":[{"content":{"parts":[{"text":"a"}]}}]}`, `{"error":{"code":1,"message":"The operation was cancelled.","status":"CANCELLED"}}`)}, fantasy.ErrCanceled, true},
		{"html", server{status: 502, ctype: "text/html", body: `<html>bad gateway</html>`}, fantasy.ErrTransient, false},
		{"blocked", server{body: sseBody(`{"promptFeedback":{"blockReason":"PROHIBITED_CONTENT"},"usageMetadata":{"promptTokenCount":3}}`)}, fantasy.ErrContentFilter, false},
		{"mid-stream", server{body: sseBody(`{"candidates":[{"content":{"parts":[{"text":"a"}]}}]}`, `{"error":{"code":500,"message":"Internal error","status":"INTERNAL"}}`)}, fantasy.ErrTransient, true},
		{"truncated", server{body: sseBody(`{"candidates":[{"content":{"parts":[{"text":"a"}]}}]}`)}, fantasy.ErrTransient, true},
		{"missing signature", server{body: sseBody(`{"candidates":[{"finishReason":"MISSING_THOUGHT_SIGNATURE"}]}`)}, fantasy.ErrReasoningRejected, true},
		{"malformed", server{body: sseBody(`{"candidates":[`)}, fantasy.ErrUnknown, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var first fantasy.Event
			var err error
			n := 0
			for ev, e := range client(t, &tc.s).Stream(t.Context(), &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}}) {
				if n == 0 {
					first = ev
				}
				n++
				err = e
			}
			if fantasy.KindOf(err) != tc.kind {
				t.Fatalf("kind %v, want %v: %v", fantasy.KindOf(err), tc.kind, err)
			}
			if started := first.Kind == fantasy.EventStart; started != tc.output {
				t.Errorf("first event %v", first.Kind)
			}
			fe := err.(*fantasy.Error)
			if fe.Message == "" {
				t.Errorf("no message: %+v", fe)
			}
			if tc.name == "mid-stream" && (fe.Status != 0 || fe.Code != "INTERNAL") {
				t.Errorf("in-stream status %d code %q", fe.Status, fe.Code)
			}
			if tc.name == "rate" && fe.RetryAfter.Seconds() != 37 {
				t.Errorf("retry after %v", fe.RetryAfter)
			}
			if strings.HasPrefix(tc.name, "cancelled") && fe.Retryable() {
				t.Errorf("a cancelled request is retryable: %+v", fe)
			}
		})
	}
}

func TestJSONReplies(t *testing.T) {
	one := `{"candidates":[{"content":{"role":"model","parts":[{"text":"hi"}]},"finishReason":"MAX_TOKENS"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":2,"totalTokenCount":3},"modelVersion":"m1","responseId":"id"}`
	for _, body := range []string{one, "[" + one + "]", `[{"candidates":[{"content":{"parts":[{"text":"h"}]}}],"modelVersion":"m1","responseId":"id"},{"candidates":[{"content":{"parts":[{"text":"i"}]},"finishReason":"MAX_TOKENS"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":2,"totalTokenCount":3}}]`} {
		r, err := generate(t, client(t, &server{ctype: "application/json", body: body}), nil)
		if err != nil || r.Text() != "hi" || r.Finish != fantasy.FinishLength || r.Info.FinishRaw != "MAX_TOKENS" || r.Usage.OutputTokens != 2 || r.Info.Model != "m1" {
			t.Errorf("%s: %+v %v", body, r, err)
		}
	}
}

func TestRequestShape(t *testing.T) {
	s := &server{body: sseBody(`{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`)}
	temp, topK := 0.5, 3
	req := fantasy.Request{
		Model:       "gemini-2.5-flash",
		System:      []fantasy.Part{fantasy.TextPart("sys")},
		Messages:    []fantasy.Message{{Role: fantasy.RoleUser, Parts: []fantasy.Part{fantasy.TextPart("<a>&"), fantasy.FilePart("image/png", []byte{1, 2}), {Kind: fantasy.PartFile, File: &fantasy.File{MediaType: "application/pdf", URL: "gs://b/f.pdf"}}}}},
		Tools:       []fantasy.ToolSpec{{Name: "t", Description: "d", Schema: jsontext.Value(`{"type":"object","properties":{"n":{"anyOf":[{"$ref":"#/$defs/N"},{"type":"null"}]}},"required":["n"],"$defs":{"N":{"type":"object"}}}`)}},
		ToolChoice:  fantasy.ToolChoice{Mode: fantasy.ToolNamed, Name: "t"},
		MaxTokens:   100,
		Temperature: &temp,
		TopK:        &topK,
		Stop:        []string{"x"},
		Reasoning:   &fantasy.ReasoningConfig{Effort: fantasy.EffortLow},
		Output:      &fantasy.OutputSchema{Schema: jsontext.Value(`{"type":"object"}`)},
		Options:     []fantasy.Option{&Options{CachedContent: "cachedContents/c", Tools: []Tool{{Extra: map[string]jsontext.Value{"googleSearch": jsontext.Value(`{}`)}}}}},
		Extra:       map[string]jsontext.Value{"safetySettings": jsontext.Value(`[{"category":"HARM_CATEGORY_HARASSMENT","threshold":"BLOCK_NONE"}]`)},
		Header:      http.Header{"X-Trace": {"1"}},
	}
	if _, err := generate(t, client(t, s), &req); err != nil {
		t.Fatal(err)
	}
	if u := s.req.URL.String(); u != DefaultBaseURL+"/models/gemini-2.5-flash:streamGenerateContent?alt=sse" {
		t.Errorf("url %s", u)
	}
	if s.req.Header.Get("X-Goog-Api-Key") != "secret" || s.req.Header.Get("X-Trace") != "1" {
		t.Errorf("headers %v", s.req.Header)
	}
	want := `{"contents":[{"role":"user","parts":[{"text":"<a>&"},{"inlineData":{"mimeType":"image/png","data":"AQI="}},{"fileData":{"mimeType":"application/pdf","fileUri":"gs://b/f.pdf"}}]}],` +
		`"systemInstruction":{"parts":[{"text":"sys"}]},` +
		`"tools":[{"functionDeclarations":[{"name":"t","description":"d","parametersJsonSchema":{"type":"object","properties":{"n":{"anyOf":[{"$ref":"#/$defs/N"},{"type":"null"}]}},"required":["n"],"$defs":{"N":{"type":"object"}}}}]},{"googleSearch":{}}],` +
		`"toolConfig":{"functionCallingConfig":{"mode":"ANY","allowedFunctionNames":["t"]}},` +
		`"generationConfig":{"maxOutputTokens":100,"temperature":0.5,"topK":3,"stopSequences":["x"],"responseMimeType":"application/json","responseJsonSchema":{"type":"object"},"thinkingConfig":{"includeThoughts":true,"thinkingBudget":2048}},` +
		`"cachedContent":"cachedContents/c","safetySettings":[{"category":"HARM_CATEGORY_HARASSMENT","threshold":"BLOCK_NONE"}]}`
	if string(s.sent) != want {
		t.Errorf("body\n got %s\nwant %s", s.sent, want)
	}
	// json.Marshal goes through MarshalJSONTo and agrees with Encode.
	w, _ := NewRequest(&req, nil)
	if b, err := json.Marshal(w); err != nil || string(b) != want {
		t.Errorf("json.Marshal %s %v", b, err)
	}
}

func TestThinkingConfig(t *testing.T) {
	budget := func(n int) *int { return &n }
	for _, tc := range []struct {
		model string
		rc    *fantasy.ReasoningConfig
		opts  *Options
		want  string
	}{
		{"gemini-2.5-flash", nil, nil, ``},
		{"gemini-2.5-flash", &fantasy.ReasoningConfig{Effort: fantasy.EffortNone}, nil, `{"thinkingBudget":0}`},
		{"gemini-2.5-flash", &fantasy.ReasoningConfig{}, nil, `{"includeThoughts":true,"thinkingBudget":-1}`},
		{"models/gemini-2.5-pro", &fantasy.ReasoningConfig{Budget: 1024}, nil, `{"includeThoughts":true,"thinkingBudget":1024}`},
		{"gemini-3-flash", &fantasy.ReasoningConfig{Effort: fantasy.EffortHigh}, nil, `{"includeThoughts":true,"thinkingLevel":"HIGH"}`},
		{"gemini-3-flash", &fantasy.ReasoningConfig{}, nil, `{"includeThoughts":true}`},
		{"gemini-3-flash", &fantasy.ReasoningConfig{Effort: fantasy.EffortLow}, &Options{HideThoughts: true}, `{"thinkingLevel":"LOW"}`},
		{"gemini-3-flash", nil, &Options{ThinkingLevel: "MEDIUM"}, `{"thinkingLevel":"MEDIUM"}`},
		{"gemini-3-flash", nil, &Options{ThinkingBudget: budget(5)}, `{"thinkingBudget":5}`},
		// The capability table: budgets clamp to the family's range,
		// levels move to the nearest supported one.
		{"gemini-2.5-flash", &fantasy.ReasoningConfig{Effort: fantasy.EffortMax}, nil, `{"includeThoughts":true,"thinkingBudget":24576}`},
		{"gemini-2.5-flash", &fantasy.ReasoningConfig{Budget: 100000}, nil, `{"includeThoughts":true,"thinkingBudget":24576}`},
		{"gemini-2.5-pro", &fantasy.ReasoningConfig{Effort: fantasy.EffortNone}, nil, `{"thinkingBudget":128}`},
		{"gemini-2.5-pro", &fantasy.ReasoningConfig{Effort: fantasy.EffortMax}, nil, `{"includeThoughts":true,"thinkingBudget":32768}`},
		{"gemini-2.5-pro", &fantasy.ReasoningConfig{Effort: fantasy.EffortXHigh}, nil, `{"includeThoughts":true,"thinkingBudget":24576}`},
		{"gemini-2.5-flash", &fantasy.ReasoningConfig{Effort: fantasy.EffortXHigh}, nil, `{"includeThoughts":true,"thinkingBudget":24576}`},
		{"gemini-3-flash", &fantasy.ReasoningConfig{Effort: fantasy.EffortXHigh}, nil, `{"includeThoughts":true,"thinkingLevel":"HIGH"}`},
		{"gemini-2.5-pro", &fantasy.ReasoningConfig{Budget: 50}, nil, `{"includeThoughts":true,"thinkingBudget":128}`},
		{"gemini-2.5-flash-lite", &fantasy.ReasoningConfig{Effort: fantasy.EffortMinimal}, nil, `{"includeThoughts":true,"thinkingBudget":512}`},
		{"gemini-2.5-flash-lite", &fantasy.ReasoningConfig{Budget: 100}, nil, `{"includeThoughts":true,"thinkingBudget":512}`},
		{"gemini-2.5-flash-lite", &fantasy.ReasoningConfig{Effort: fantasy.EffortNone}, nil, `{"thinkingBudget":0}`},
		{"gemini-3.1-pro-preview", &fantasy.ReasoningConfig{Effort: fantasy.EffortMinimal}, nil, `{"includeThoughts":true,"thinkingLevel":"LOW"}`},
		{"gemini-3.1-pro-preview", &fantasy.ReasoningConfig{Effort: fantasy.EffortMedium}, nil, `{"includeThoughts":true,"thinkingLevel":"HIGH"}`},
		{"gemini-3.1-pro-preview", &fantasy.ReasoningConfig{Effort: fantasy.EffortNone}, nil, `{"thinkingLevel":"LOW"}`},
		{"gemini-3.5-flash-lite", &fantasy.ReasoningConfig{Effort: fantasy.EffortNone}, nil, `{"thinkingLevel":"MINIMAL"}`},
		{"gemini-3.5-flash", &fantasy.ReasoningConfig{Effort: fantasy.EffortMedium}, nil, `{"includeThoughts":true,"thinkingLevel":"MEDIUM"}`},
		{"gemini-3-flash", &fantasy.ReasoningConfig{Budget: 50000}, nil, `{"includeThoughts":true,"thinkingBudget":50000}`},
		{"gemini-flash-lite-latest", &fantasy.ReasoningConfig{Effort: fantasy.EffortLow}, nil, `{"includeThoughts":true,"thinkingLevel":"LOW"}`},
		{"gemma-3-27b-it", &fantasy.ReasoningConfig{Effort: fantasy.EffortHigh}, nil, ``},
		{"gemini-2.0-flash", &fantasy.ReasoningConfig{Effort: fantasy.EffortHigh}, nil, ``},
		{"gemini-2.0-flash", &fantasy.ReasoningConfig{Budget: 999}, nil, `{"includeThoughts":true,"thinkingBudget":999}`},
	} {
		req := fantasy.Request{Model: tc.model, Reasoning: tc.rc}
		if tc.opts != nil {
			req.Options = []fantasy.Option{tc.opts}
		}
		w, err := NewRequest(&req, nil)
		if err != nil {
			t.Fatal(err)
		}
		var got string
		if w.GenerationConfig != nil && w.GenerationConfig.ThinkingConfig != nil {
			var e enc
			e.generationConfig(&GenerationConfig{ThinkingConfig: w.GenerationConfig.ThinkingConfig})
			got = strings.TrimSuffix(strings.TrimPrefix(string(e.B), `{"thinkingConfig":`), "}")
		}
		if got != tc.want {
			t.Errorf("%s %+v %+v: %s, want %s", tc.model, tc.rc, tc.opts, got, tc.want)
		}
	}
	_, err := NewRequest(&fantasy.Request{Options: []fantasy.Option{&Options{ThinkingLevel: "LOW", ThinkingBudget: budget(1)}}}, nil)
	if fantasy.KindOf(err) != fantasy.ErrInvalidRequest {
		t.Errorf("both level and budget: %v", err)
	}
}

func TestSanitize(t *testing.T) {
	const self = `{"anyOf":[{"$ref":"#/$defs/A"},{"type":"null"}]}`
	const str = `{"anyOf":[{"type":"string"},{"type":"null"}]}`
	for _, tc := range []struct{ name, in, want string }{
		{"no refs", `{"type":"object"}`, `{"type":"object"}`},
		{
			// Only A.x loops; the root's a points into the cycle without
			// closing it, and the nullable strings are not references.
			"self loop",
			`{"properties":{"a":` + self + `,"s":` + str + `},"required":["a","s"],"$defs":{"A":{"properties":{"x":` + self + `,"s":` + str + `},"required":["x","s"]}}}`,
			`{"properties":{"a":` + self + `,"s":` + str + `},"required":["a","s"],"$defs":{"A":{"properties":{"x":` + self + `,"s":` + str + `},"required":["s"]}}}`,
		},
		{
			"mutual",
			`{"$defs":{"A":{"properties":{"b":{"anyOf":[{"$ref":"#/$defs/B"},{"type":"null"}]}},"required":["b"]},"B":{"properties":{"a":{"anyOf":[{"type":"null"},{"$ref":"#/$defs/A"}]},"c":{"anyOf":[{"$ref":"#/$defs/C"},{"type":"null"}]}},"required":["a","c"]},"C":{"type":"object"}}}`,
			`{"$defs":{"A":{"properties":{"b":{"anyOf":[{"$ref":"#/$defs/B"},{"type":"null"}]}},"required":[]},"B":{"properties":{"a":{"anyOf":[{"type":"null"},{"$ref":"#/$defs/A"}]},"c":{"anyOf":[{"$ref":"#/$defs/C"},{"type":"null"}]}},"required":["c"]},"C":{"type":"object"}}}`,
		},
		{
			"root",
			`{"properties":{"up":{"anyOf":[{"$ref":"#"},{"type":"null"}]},"s":` + str + `},"required":["up","s"]}`,
			`{"properties":{"up":{"anyOf":[{"$ref":"#"},{"type":"null"}]},"s":` + str + `},"required":["s"]}`,
		},
		{"invalid", `{"$ref":"#/x","type":"null"`, `{"$ref":"#/x","type":"null"`}, // goes out as given
	} {
		if got := string(sanitize(jsontext.Value(tc.in))); got != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", tc.name, got, tc.want)
		}
	}
}

func TestPathAndAdapter(t *testing.T) {
	if p := Path("tunedModels/x"); p != "/tunedModels/x:streamGenerateContent?alt=sse" {
		t.Error(p)
	}
	s := &server{status: 200, body: sseBody(`{"candidates":[{"content":{"parts":[{"functionCall":{"id":"x","name":"f"}}]},"finishReason":"STOP"}]}`)}
	c := &Client{Transport: transport.Client{BaseURL: "https://vertex", HTTP: &http.Client{Transport: s}}}
	c.Adapter.Prepare = func(_ context.Context, c *Call) error {
		r := c.Request
		for i := range r.Contents {
			for j := range r.Contents[i].Parts {
				if f := r.Contents[i].Parts[j].FunctionCall; f != nil {
					f.ID = "" // Vertex rejects ids
				}
			}
		}
		c.Header.Set("Authorization", "Bearer t")
		c.Path = "/projects/p/locations/l/publishers/google/models/" + r.Model + ":streamGenerateContent?alt=sse"
		return nil
	}
	c.Adapter.Events = func(resp *http.Response) sse.Source { return sse.NewReader(resp.Body) }
	req := fantasy.Request{Model: "g", Messages: []fantasy.Message{fantasy.User("hi"),
		{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{fantasy.ToolCallPart(fantasy.ToolCall{ID: "x", Name: "f", Input: jsontext.Value(`{}`)})}}}}
	r, err := generate(t, checked(t, c), &req)
	if err != nil {
		t.Fatal(err)
	}
	if s.req.URL.Path != "/projects/p/locations/l/publishers/google/models/g:streamGenerateContent" || bytes.Contains(s.sent, []byte(`"id"`)) || s.req.Header.Get("Authorization") != "Bearer t" {
		t.Errorf("%s %s %v", s.req.URL, s.sent, s.req.Header)
	}
	if tc := r.Message.ToolCalls(); len(tc) != 1 || string(tc[0].Input) != "{}" || r.Finish != fantasy.FinishToolCalls {
		t.Errorf("%+v", r)
	}
}

func TestProviderPartRoundTrip(t *testing.T) {
	s := &server{body: sseBody(`{"candidates":[{"content":{"parts":[{"executableCode":{"language":"PYTHON","code":"print(1)"},"thoughtSignature":"` + b64(sigA) + `"},{"codeExecutionResult":{"outcome":"OUTCOME_OK","output":"1\n"}},{"text":"1"}]},"finishReason":"STOP"}]}`)}
	r, err := generate(t, client(t, s), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Message.Parts) != 3 || r.Message.Parts[0].Provider.Type != "executableCode" || r.Message.Parts[1].Provider.Type != "codeExecutionResult" {
		t.Fatalf("%+v", r.Message.Parts)
	}
	w, _ := NewRequest(&fantasy.Request{Model: "gemini-x", Messages: []fantasy.Message{r.Message}}, nil)
	b, _, _ := encode(w, nil)
	want := `{"contents":[{"role":"model","parts":[{"thoughtSignature":"` + b64(sigA) + `","executableCode":{"language":"PYTHON","code":"print(1)"}},{"codeExecutionResult":{"outcome":"OUTCOME_OK","output":"1\n"}},{"text":"1"}]}]}`
	if string(b) != want {
		t.Errorf("\n got %s\nwant %s", b, want)
	}
}

func TestBreakClosesBody(t *testing.T) {
	body := &closeRecorder{Reader: strings.NewReader(sseBody(`{"candidates":[{"content":{"parts":[{"text":"a"}]}}]}`, `{"candidates":[{"content":{"parts":[{"text":"b"}]},"finishReason":"STOP"}]}`))}
	c := New("k")
	c.Transport.HTTP = &http.Client{Transport: fantasyRT(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: body, Request: r}, nil
	})}
	for range c.Stream(t.Context(), &fantasy.Request{Model: "m"}) {
		break
	}
	if !body.closed {
		t.Fatal("body not closed")
	}
}

type fantasyRT func(*http.Request) (*http.Response, error)

func (f fantasyRT) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type closeRecorder struct {
	io.Reader
	closed bool
}

func (c *closeRecorder) Close() error { c.closed = true; return nil }

func TestStreamExactness(t *testing.T) {
	sig := b64(sigA)
	// A signed text chunk is not merged with the next; a signed thought is
	// its own part; a call cut off by MAX_TOKENS is Invalid.
	s := &server{body: sseBody(
		`{"candidates":[{"content":{"parts":[{"text":"a","thought":true},{"text":"b","thought":true,"thoughtSignature":"`+sig+`"},{"text":"c","thought":true}]}}]}`,
		`{"candidates":[{"content":{"parts":[{"text":"x","thoughtSignature":"`+sig+`"},{"text":"y"}]}}]}`,
		`{"candidates":[{"content":{"parts":[{"functionCall":{"id":"1","name":"f","args":{"a":"tru"}}}]},"finishReason":"MAX_TOKENS"}]}`,
	)}
	r, err := generate(t, client(t, s), nil)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range r.Message.Parts {
		switch p.Kind {
		case fantasy.PartReasoning:
			got = append(got, "r:"+p.Reasoning.Text+":"+b64(p.Reasoning.Signature))
		case fantasy.PartText:
			got = append(got, "t:"+p.Text)
		case fantasy.PartToolCall:
			got = append(got, "c:"+string(p.ToolCall.Input))
			if !p.ToolCall.Invalid {
				t.Error("cut-off call not invalid")
			}
		}
	}
	want := []string{"r:a:", "r:b:" + sig, "r:c:", "r::" + sig, "t:x", "t:y", `c:"{\"a\":\"tru\"}"`}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("\n got %v\nwant %v", got, want)
	}
	if r.Finish != fantasy.FinishLength {
		t.Errorf("finish %v", r.Finish)
	}
	// Gemini 2.5 does not validate signatures: no placeholder.
	w, _ := NewRequest(&fantasy.Request{Model: "gemini-2.5-flash", Messages: []fantasy.Message{fantasy.User("q"),
		{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{fantasy.ToolCallPart(fantasy.ToolCall{ID: "1", Name: "f", Input: jsontext.Value(`{}`)})}}}}, nil)
	if sig := w.Contents[1].Parts[0].ThoughtSignature; sig != nil {
		t.Errorf("placeholder sent to 2.5: %q", sig)
	}
}

// TestMadeUpCallIDs pins deterministic IDs for calls sent without one
// (Gemini 2.5), so recordings replay identically.
func TestMadeUpCallIDs(t *testing.T) {
	s := &server{body: sseBody(
		`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"a","args":{}}},{"functionCall":{"name":"b","args":{}}}]}}]}`,
		`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"id":"given","name":"c","args":{}}}]},"finishReason":"STOP"}]}`,
	)}
	for range 2 {
		r, err := generate(t, client(t, s), nil)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, p := range r.Message.Parts {
			if p.Kind == fantasy.PartToolCall {
				ids = append(ids, p.ToolCall.ID)
			}
		}
		if strings.Join(ids, ",") != "call_1,call_2,given" {
			t.Fatalf("ids %v", ids)
		}
	}
}

// TestRoundTripSignatureEdges streams unusual signature placements and
// checks the replayed model turn equals what was received.
func TestRoundTripSignatureEdges(t *testing.T) {
	sig := b64(sigA)
	for name, parts := range map[string]string{
		"signed empty text before code":      `[{"text":"","thoughtSignature":"` + sig + `"},{"executableCode":{"language":"PYTHON","code":"1"}}]`,
		"signature on a later parallel call": `[{"functionCall":{"id":"a","name":"f","args":{}}},{"functionCall":{"id":"b","name":"f","args":{}},"thoughtSignature":"` + sig + `"}]`,
	} {
		t.Run(name, func(t *testing.T) {
			s := &server{body: sseBody(`{"candidates":[{"content":{"role":"model","parts":` + parts + `},"finishReason":"STOP"}]}`)}
			r, err := generate(t, client(t, s), nil)
			if err != nil {
				t.Fatal(err)
			}
			// The model turn is current (no user message after it).
			w, err := NewRequest(&fantasy.Request{Model: "gemini-3-flash", Messages: []fantasy.Message{fantasy.User("q"), r.Message}}, nil)
			if err != nil {
				t.Fatal(err)
			}
			var e enc
			e.List(len(w.Contents[1].Parts), func(i int) { e.part(&w.Contents[1].Parts[i]) })
			var got, want any
			json.Unmarshal(e.B, &got)
			json.Unmarshal([]byte(parts), &want)
			if canon(t, got) != canon(t, want) {
				t.Fatalf("\n got %s\nwant %s", e.B, parts)
			}
		})
	}
	// A pending signature before a provider part is not lost.
	w, _ := NewRequest(&fantasy.Request{Model: "gemini-3-flash", Messages: []fantasy.Message{{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{
		{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Signature: sigA, Producer: "generatecontent:gemini-3-flash"}},
		{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: "generatecontent:gemini-3-flash", Type: "executableCode", Data: jsontext.Value(`{"executableCode":{"code":"1"}}`)}},
	}}}}, nil)
	body, release, _ := encode(w, nil)
	defer release()
	if want := `{"contents":[{"role":"model","parts":[{"text":"","thoughtSignature":"` + sig + `"},{"executableCode":{"code":"1"}}]}]}`; string(body) != want {
		t.Errorf("\n got %s\nwant %s", body, want)
	}
}

// TestStreamUsageAsItArrives: usage is reported with the chunk that carries
// it, so a stream that fails midway still says what it cost. Unchanged
// totals are not repeated, and the last ones win.
func TestStreamUsageAsItArrives(t *testing.T) {
	const (
		one  = `{"candidates":[{"content":{"parts":[{"text":"a"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":1,"totalTokenCount":11}}`
		same = `{"candidates":[{"content":{"parts":[{"text":"b"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":1,"totalTokenCount":11}}`
		two  = `{"candidates":[{"content":{"parts":[{"text":"c"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":7,"totalTokenCount":17}}`
		stop = `{"candidates":[{"finishReason":"STOP"}]}`
		bad  = `{"candidates":[{"content":{"parts":[{"text":"d"}]}}],"usageMetadata":{"promptTokenCount":"ten"}}`
	)
	for name, tc := range map[string]struct {
		chunks []string
		kind   fantasy.ErrorKind // of the error; ignored when fail is false
		fail   bool
	}{
		"finished":            {[]string{one, same, two, stop}, 0, false},
		"error in the stream": {[]string{one, same, two, `{"error":{"code":500,"message":"Internal error","status":"INTERNAL"}}`}, fantasy.ErrTransient, true},
		"cut off":             {[]string{one, same, two}, fantasy.ErrTransient, true},
		"malformed usage":     {[]string{one, same, two, bad, stop}, fantasy.ErrUnknown, true},
	} {
		t.Run(name, func(t *testing.T) {
			var got []fantasy.Usage
			var text strings.Builder
			var err error
			for ev, e := range client(t, &server{body: sseBody(tc.chunks...)}).Stream(t.Context(), &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}}) {
				switch {
				case e != nil:
					err = e
				case ev.Kind == fantasy.EventUsage:
					got = append(got, *ev.Usage)
				case ev.Kind == fantasy.EventTextDelta:
					text.WriteString(ev.Delta)
				}
			}
			want := []fantasy.Usage{{InputTokens: 10, OutputTokens: 1}, {InputTokens: 10, OutputTokens: 7}}
			if !slices.Equal(got, want) {
				t.Errorf("usage events %+v, want %+v", got, want)
			}
			if (err != nil) != tc.fail || tc.fail && fantasy.KindOf(err) != tc.kind {
				t.Errorf("error %v", err)
			}
			if name == "malformed usage" && text.String() != "abcd" {
				t.Errorf("malformed usage cut the text short: %q", text.String())
			}
		})
	}
}
