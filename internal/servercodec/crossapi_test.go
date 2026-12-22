package servercodec_test

import (
	"encoding/json/v2"
	"errors"
	"io"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/api/converse"
	"charm.land/fantasy/v2/api/generatecontent"
	"charm.land/fantasy/v2/api/messages"
	"charm.land/fantasy/v2/api/responses"
	"charm.land/fantasy/v2/internal/servercodec"
)

// What the five api packages have to agree on for a request decoded from one
// API to go out through another, and for their stream encoders to refuse the
// same streams.

// decoded is what every package's *Decoded has.
type decoded interface {
	SetModel(string)
	Unmodeled() []string
	DropUnmodeled(...string)
}

type api struct {
	decode func(model, body string) (decoded, *fantasy.Request, error)
	encode func(*fantasy.Request) (any, error)
	stream func(io.Writer) servercodec.Encoder
}

var apis = map[string]api{
	chatcompletions.API: {
		func(_, body string) (decoded, *fantasy.Request, error) {
			d, err := chatcompletions.DecodeRequest([]byte(body))
			if err != nil {
				return nil, nil, err
			}
			return d, d.Request, nil
		},
		func(r *fantasy.Request) (any, error) { return chatcompletions.NewRequest(r, nil) },
		func(w io.Writer) servercodec.Encoder {
			return chatcompletions.NewStreamEncoder(w, chatcompletions.EncodeOptions{})
		},
	},
	messages.API: {
		func(_, body string) (decoded, *fantasy.Request, error) {
			d, err := messages.DecodeRequest([]byte(body))
			if err != nil {
				return nil, nil, err
			}
			return d, d.Request, nil
		},
		func(r *fantasy.Request) (any, error) { return messages.NewRequest(r, nil) },
		func(w io.Writer) servercodec.Encoder {
			return messages.NewStreamEncoder(w, messages.EncodeOptions{})
		},
	},
	responses.API: {
		func(_, body string) (decoded, *fantasy.Request, error) {
			d, err := responses.DecodeRequest([]byte(body))
			if err != nil {
				return nil, nil, err
			}
			return d, d.Request, nil
		},
		func(r *fantasy.Request) (any, error) { return responses.NewRequest(r, nil) },
		func(w io.Writer) servercodec.Encoder {
			return responses.NewStreamEncoder(w, responses.EncodeOptions{})
		},
	},
	generatecontent.API: {
		func(model, body string) (decoded, *fantasy.Request, error) {
			d, err := generatecontent.DecodeRequest(model, []byte(body))
			if err != nil {
				return nil, nil, err
			}
			return d, d.Request, nil
		},
		func(r *fantasy.Request) (any, error) { return generatecontent.NewRequest(r, nil) },
		func(w io.Writer) servercodec.Encoder {
			return generatecontent.NewStreamEncoder(w, generatecontent.EncodeOptions{})
		},
	},
	converse.API: {
		func(model, body string) (decoded, *fantasy.Request, error) {
			d, err := converse.DecodeRequest(model, []byte(body))
			if err != nil {
				return nil, nil, err
			}
			return d, d.Request, nil
		},
		func(r *fantasy.Request) (any, error) { return converse.NewRequest(r, nil) },
		func(w io.Writer) servercodec.Encoder {
			return converse.NewStreamEncoder(w, converse.EncodeOptions{})
		},
	},
}

func mustDecode(t *testing.T, name, body string) (decoded, *fantasy.Request) {
	t.Helper()
	d, r, err := apis[name].decode("m", body)
	if err != nil {
		t.Fatalf("%s: %v\n%s", name, err, body)
	}
	return d, r
}

func mustEncode(t *testing.T, name string, r *fantasy.Request) string {
	t.Helper()
	w, err := apis[name].encode(r)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	b, err := json.Marshal(w)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return string(b)
}

// TestDecodedSetModel: renaming the model a request goes to keeps the
// reasoning and provider blocks of its history, which the converters replay
// only to the model that made them.
func TestDecodedSetModel(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		want []string
	}{
		responses.API: {
			`{"model":"m","input":[{"role":"user","content":"hi"},{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"ENC"},{"type":"function_call","call_id":"c","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"c","output":"ok"}],"tools":[{"type":"function","name":"f","parameters":{"type":"object"}}]}`,
			[]string{`"encrypted_content":"ENC"`, `"id":"rs_1"`},
		},
		messages.API: {
			`{"model":"m","max_tokens":9,"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"thinking","thinking":"t","signature":"SIG"},{"type":"server_tool_use","id":"srvtoolu_1","name":"web_search","input":{"query":"q"}},{"type":"web_search_tool_result","tool_use_id":"srvtoolu_1","content":[]},{"type":"text","text":"done"}]}]}`,
			[]string{`"signature":"SIG"`, `"type":"server_tool_use"`, `"type":"web_search_tool_result"`},
		},
		chatcompletions.API: {
			`{"model":"m","messages":[{"role":"user","content":"hi"},{"role":"assistant","reasoning_content":"think","tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"{}"}}]},{"role":"tool","tool_call_id":"c","content":"ok"}]}`,
			[]string{`"reasoning_content":"think"`},
		},
		converse.API: {
			`{"messages":[{"role":"user","content":[{"text":"hi"}]},{"role":"assistant","content":[{"reasoningContent":{"reasoningText":{"text":"t","signature":"SIG"}}},{"toolUse":{"toolUseId":"c","name":"f","input":{}}}]},{"role":"user","content":[{"toolResult":{"toolUseId":"c","content":[{"text":"ok"}]}}]}],"toolConfig":{"tools":[{"toolSpec":{"name":"f","inputSchema":{"json":{"type":"object"}}}}]}}`,
			[]string{`"signature":"SIG"`},
		},
		generatecontent.API: {
			`{"contents":[{"role":"user","parts":[{"text":"hi"}]},{"role":"model","parts":[{"text":"t","thought":true,"thoughtSignature":"U0lH"},{"executableCode":{"code":"1"}}]}]}`,
			[]string{`"thoughtSignature":"U0lH"`, `"executableCode"`},
		},
	} {
		t.Run(name, func(t *testing.T) {
			d, r := mustDecode(t, name, tc.body)
			d.SetModel("upstream")
			if r.Model != "upstream" {
				t.Errorf("model %q", r.Model)
			}
			for _, m := range r.Messages {
				for _, p := range m.Parts {
					if p.Reasoning != nil && !p.Reasoning.From(name, "upstream") || p.Provider != nil && !p.Provider.From(name, "upstream") {
						t.Errorf("%v part not made over to the new model: %+v %+v", p.Kind, p.Reasoning, p.Provider)
					}
				}
			}
			got := mustEncode(t, name, r)
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Errorf("lost %s: %s", want, got)
				}
			}
		})
	}
}

// TestSetModel: only what the API made for the model being replaced changes
// hands, at any depth and with an app's tag.
func TestSetModel(t *testing.T) {
	reasoning := func(producer string) fantasy.Part {
		return fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Producer: producer}}
	}
	result := fantasy.ToolResultPart(fantasy.ToolResult{Parts: []fantasy.Part{reasoning("a:old")}})
	block := fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: "a:old"}}
	r := &fantasy.Request{Model: "old", Messages: []fantasy.Message{{Parts: []fantasy.Part{
		reasoning("a:old"), reasoning("a:old#tag"), reasoning("a:older"), reasoning("b:old"), reasoning(""), block, result,
	}}}}
	servercodec.SetModel(r, "a", "new")
	p := r.Messages[0].Parts
	for i, want := range []string{"a:new", "a:new#tag", "a:older", "b:old", ""} {
		if got := p[i].Reasoning.Producer; got != want {
			t.Errorf("part %d: producer %q, want %q", i, got, want)
		}
	}
	if r.Model != "new" || p[5].Provider.Producer != "a:new" || p[6].ToolResult.Parts[0].Reasoning.Producer != "a:new" {
		t.Errorf("request %+v", r)
	}
	servercodec.SetModel(nil, "a", "new")
}

// TestGeminiCallsWithoutIDs: Gemini pairs a response with its call by name
// and order when neither has an id. Every other API needs one, so a pair
// survives a trip through each of them.
func TestGeminiCallsWithoutIDs(t *testing.T) {
	_, r := mustDecode(t, generatecontent.API, `{"contents":[
		{"role":"user","parts":[{"text":"go"}]},
		{"role":"model","parts":[{"functionCall":{"name":"f","args":{"n":1}}},{"functionCall":{"name":"f","args":{"n":2}}},{"functionCall":{"name":"g","args":{"n":3}}}]},
		{"role":"user","parts":[{"functionResponse":{"name":"g","response":{"output":"3"}}},{"functionResponse":{"name":"f","response":{"output":"1"}}},{"functionResponse":{"name":"f","response":{"output":"2"}}}]},
		{"role":"model","parts":[{"functionCall":{"id":"call_4","name":"g","args":{"n":4}}},{"functionCall":{"name":"f","args":{"n":5}}}]},
		{"role":"user","parts":[{"functionResponse":{"name":"f","response":{"output":"5"}}},{"functionResponse":{"name":"g","response":{"output":"4"}}}]}
	],"tools":[{"functionDeclarations":[{"name":"f","parametersJsonSchema":{"type":"object"}},{"name":"g","parametersJsonSchema":{"type":"object"}}]}]}`)
	check := func(t *testing.T, r *fantasy.Request) {
		t.Helper()
		args := map[string]string{}
		var ids []string
		results := 0
		for _, m := range r.Messages {
			for _, p := range m.Parts {
				if c := p.ToolCall; c != nil {
					if _, dup := args[c.ID]; dup || c.ID == "" {
						t.Errorf("call id %q is empty or used twice", c.ID)
					}
					args[c.ID] = string(c.Input)
					ids = append(ids, c.ID)
				}
				if res := p.ToolResult; res != nil {
					results++
					if want := `{"n":` + res.Parts[0].Text + `}`; args[res.CallID] != want {
						t.Errorf("result %s answers call %q with %s", res.Parts[0].Text, res.CallID, args[res.CallID])
					}
				}
			}
		}
		// The client's own call_4 is passed over.
		if got := strings.Join(ids, " "); results != 5 || got != "call_1 call_2 call_3 call_4 call_5" {
			t.Errorf("%d results for calls %s", results, got)
		}
	}
	check(t, r)
	for name := range apis {
		t.Run(name, func(t *testing.T) {
			_, again := mustDecode(t, name, mustEncode(t, name, r))
			check(t, again)
		})
	}
}

// TestCustomToolCrossesAPIs: "type":"custom" is how the Messages API spells a
// client tool, and says nothing to any other API.
func TestCustomToolCrossesAPIs(t *testing.T) {
	_, r := mustDecode(t, messages.API, `{"model":"m","max_tokens":64,"messages":[{"role":"user","content":"hi"}],"tools":[{"type":"custom","name":"f","description":"d","input_schema":{"type":"object"}}]}`)
	if len(r.Tools) != 1 || r.Tools[0].Extra != nil {
		t.Fatalf("tools %+v", r.Tools)
	}
	for name := range apis {
		t.Run(name, func(t *testing.T) {
			body := mustEncode(t, name, r)
			if strings.Contains(body, "custom") {
				t.Errorf("custom reached the wire: %s", body)
			}
			d, again := mustDecode(t, name, body)
			if len(again.Tools) != 1 || again.Tools[0].Name != "f" || again.Tools[0].Description != "d" || string(again.Tools[0].Schema) != `{"type":"object"}` || d.Unmodeled() != nil {
				t.Errorf("tools %+v, unmodeled %q from %s", again.Tools, d.Unmodeled(), body)
			}
		})
	}
}

// TestChatFilesCrossAPIs: a PDF and an image given by URL in a chat request
// reach every API that takes them, and the one that does not says so.
func TestChatFilesCrossAPIs(t *testing.T) {
	_, pdf := mustDecode(t, chatcompletions.API, `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"read"},{"type":"file","file":{"filename":"a.pdf","file_data":"data:application/pdf;base64,YQ=="}}]}]}`)
	_, image := mustDecode(t, chatcompletions.API, `{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://x/a.png"}}]}]}`)
	for name, want := range map[string]struct{ pdf, image string }{
		chatcompletions.API: {`{"file_data":"data:application/pdf;base64,YQ==","filename":"a.pdf"}`, `"image_url":{"url":"https://x/a.png"}`},
		messages.API:        {`"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"YQ=="}`, `"type":"image","source":{"type":"url","url":"https://x/a.png"}`},
		responses.API:       {`"file_data":"data:application/pdf;base64,YQ=="`, `"image_url":"https://x/a.png"`},
		generatecontent.API: {`"inlineData":{"mimeType":"application/pdf","data":"YQ=="}`, `"fileUri":"https://x/a.png"`},
		converse.API:        {`"document":{"format":"pdf"`, ``},
	} {
		t.Run(name, func(t *testing.T) {
			if got := mustEncode(t, name, pdf); !strings.Contains(got, want.pdf) {
				t.Errorf("pdf: no %s in %s", want.pdf, got)
			}
			if want.image == "" {
				if _, err := apis[name].encode(image); fantasy.KindOf(err) != fantasy.ErrInvalidRequest {
					t.Errorf("image URL: %v", err)
				}
				return
			}
			if got := mustEncode(t, name, image); !strings.Contains(got, want.image) {
				t.Errorf("image: no %s in %s", want.image, got)
			}
		})
	}
}

// TestEmptyToolResultCrossesAPIs: a chat tool message with empty content is a
// result in every API, not a missing one.
func TestEmptyToolResultCrossesAPIs(t *testing.T) {
	_, r := mustDecode(t, chatcompletions.API, `{"model":"m","messages":[{"role":"user","content":"hi"},{"role":"assistant","tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"{}"}}]},{"role":"tool","tool_call_id":"c","content":""}],"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object"}}}]}`)
	for name := range apis {
		t.Run(name, func(t *testing.T) {
			_, again := mustDecode(t, name, mustEncode(t, name, r))
			last := again.Messages[len(again.Messages)-1].Parts
			if len(last) != 1 || last[0].ToolResult == nil || last[0].ToolResult.CallID != "c" {
				t.Errorf("last message %+v", last)
			}
		})
	}
}

// TestStreamEncodersRefuseBrokenStreams: every package's encoder refuses each
// event that breaks the stream contract without writing, refuses all that
// follow with the same error, and still ends the reply through Fail.
func TestStreamEncodersRefuseBrokenStreams(t *testing.T) {
	start := fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "r", Model: "m"}}
	open := func(i int, p fantasy.Part) fantasy.Event {
		return fantasy.Event{Kind: fantasy.EventPartStart, Index: i, Part: &p}
	}
	end := func(i int, p fantasy.Part) fantasy.Event {
		return fantasy.Event{Kind: fantasy.EventPartEnd, Index: i, Part: &p}
	}
	delta := func(kind fantasy.EventKind, i int) fantasy.Event {
		return fantasy.Event{Kind: kind, Index: i, Delta: "{}"}
	}
	text, thought := fantasy.Part{Kind: fantasy.PartText}, fantasy.Part{Kind: fantasy.PartReasoning}
	whole := fantasy.TextPart("{}")
	call := fantasy.ToolCallPart(fantasy.ToolCall{ID: "c", Name: "f", Input: []byte("{}")})
	finish := fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop}
	broken := map[string][]fantasy.Event{ // the last event of each is the one refused
		"start without info":       {{Kind: fantasy.EventStart}},
		"part start without part":  {start, {Kind: fantasy.EventPartStart}},
		"part started twice":       {start, open(0, text), open(0, text)},
		"part restarted":           {start, open(0, text), end(0, whole), open(0, text)},
		"zero part kind":           {start, open(0, fantasy.Part{})},
		"future part kind":         {start, open(0, fantasy.Part{Kind: fantasy.PartProvider + 1})},
		"tool call without call":   {start, open(0, fantasy.Part{Kind: fantasy.PartToolCall})},
		"text delta before start":  {start, delta(fantasy.EventTextDelta, 0)},
		"empty delta before start": {start, {Kind: fantasy.EventReasoningDelta}},
		"input delta before start": {start, delta(fantasy.EventToolInputDelta, 0)},
		"delta after end":          {start, open(0, text), end(0, whole), delta(fantasy.EventTextDelta, 0)},
		"text delta on reasoning":  {start, open(0, thought), delta(fantasy.EventTextDelta, 0)},
		"reasoning delta on text":  {start, open(0, text), delta(fantasy.EventReasoningDelta, 0)},
		"input delta on text":      {start, open(0, text), delta(fantasy.EventToolInputDelta, 0)},
		"text delta on tool call":  {start, open(0, call), delta(fantasy.EventTextDelta, 0)},
		"end before start":         {start, end(0, whole)},
		"end without part":         {start, open(0, text), {Kind: fantasy.EventPartEnd}},
		"end of another kind":      {start, open(0, text), end(0, call)},
		"part ended twice":         {start, open(0, text), end(0, whole), end(0, whole)},
		"reasoning without any":    {start, open(0, thought), end(0, thought)},
		"finish with open part":    {start, open(0, text), delta(fantasy.EventTextDelta, 0), finish},
	}
	for name, a := range apis {
		for rule, evs := range broken {
			t.Run(name+"/"+rule, func(t *testing.T) {
				var out strings.Builder
				e, last := a.stream(&out), len(evs)-1
				for _, ev := range evs[:last] {
					if err := e.Event(ev); err != nil {
						t.Fatalf("%v event: %v", ev.Kind, err)
					}
				}
				size := out.Len()
				broken := e.Event(evs[last])
				if fe, ok := errors.AsType[*fantasy.Error](broken); !ok || fe.Kind != fantasy.ErrInvalidRequest || fe.API != name || fe.Param != "events" {
					t.Fatalf("got %v, want ErrInvalidRequest of %s", broken, name)
				}
				for _, ev := range []fantasy.Event{start, open(9, text), {Kind: fantasy.EventKeepalive}, finish} {
					if err := e.Event(ev); err != broken {
						t.Errorf("%v event after it: %v, want the same error", ev.Kind, err)
					}
				}
				if out.Len() != size {
					t.Errorf("wrote %q", out.String()[size:])
				}
				if err := e.Fail(broken); err != nil || out.Len() == size {
					t.Errorf("Fail: %v, wrote %q", err, out.String()[size:])
				}
				if err := e.Fail(broken); !errors.Is(err, servercodec.ErrStreamFailed) {
					t.Errorf("second Fail: %v", err)
				}
			})
		}
	}
}
