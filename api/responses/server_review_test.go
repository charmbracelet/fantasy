package responses

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
)

// invalidParam returns the Param of DecodeRequest's invalid-request error.
func invalidParam(t *testing.T, body string) string {
	t.Helper()
	req, err := decodeReq([]byte(body))
	if err == nil {
		t.Fatalf("accepted %s (request %+v)", body, req)
	}
	var fe *fantasy.Error
	if !errors.As(err, &fe) || fe.Kind != fantasy.ErrInvalidRequest {
		t.Fatalf("%s: got %v, want ErrInvalidRequest", body, err)
	}
	return fe.Param
}

// TestServerStreamForeignReasoningStripped: a reasoning part whose producer is
// only known at its end (the client starts a reasoning part before its
// Reasoning) must not write another API's encrypted content or id: the item
// is text-only and does not replay.
func TestServerStreamForeignReasoningStripped(t *testing.T) {
	for name, end := range map[string]*fantasy.Reasoning{
		"other api": {Producer: fantasy.ProducerOf("messages", "claude-x"), Text: "let me think", Encrypted: []byte("EqQBCkYIBxA"), ID: "rs_foreign"},
		"gemini":    {Producer: fantasy.ProducerOf("generatecontent", "gemini"), Text: "let me think", Encrypted: []byte("Z2VtaW5p"), ID: "rs_gem"},
		"unsigned":  {Text: "let me think"},
	} {
		t.Run(name, func(t *testing.T) {
			var out strings.Builder
			e := NewStreamEncoder(&out, EncodeOptions{Model: "gpt-x"})
			events := []fantasy.Event{
				{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning}},
				{Kind: fantasy.EventReasoningDelta, Index: 0, Delta: "let me "},
				{Kind: fantasy.EventReasoningDelta, Index: 0, Delta: "think"},
				{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: end}},
				{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
			}
			for _, ev := range events {
				if err := e.Event(ev); err != nil {
					t.Fatalf("%v: %v", ev.Kind, err)
				}
			}
			wire := out.String()
			if strings.Contains(wire, "encrypted_content") || strings.Contains(wire, "rs_foreign") || strings.Contains(wire, "rs_gem") {
				t.Errorf("foreign reasoning reached the wire:\n%s", wire)
			}
			got := gather(t, serverEvents(t, []byte(wire), true, "gpt-x"))
			r := got.Message.Parts[0].Reasoning
			if r == nil || r.Text != "let me think" || len(r.Encrypted) != 0 || r.ID != "" {
				t.Errorf("client reasoning: %+v", r)
			}
			next := &fantasy.Request{Model: "gpt-x", Messages: []fantasy.Message{got.Message, fantasy.User("next")}}
			w, err := NewRequest(next, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, it := range w.Input {
				if it.Type == ItemReasoning {
					t.Errorf("foreign reasoning replays: %+v", it)
				}
			}
		})
	}
}

func TestEncodeResponseForeignReasoningStripped(t *testing.T) {
	foreign := fantasy.ProducerOf("messages", "claude-x")
	for name, p := range map[string]fantasy.Part{
		"other api": {Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Producer: foreign, Text: "think", Encrypted: []byte("EqQBCkYIBxA"), ID: "rs_foreign"}},
		"unsigned":  {Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: "think"}},
		"nil":       {Kind: fantasy.PartReasoning},
	} {
		t.Run(name, func(t *testing.T) {
			body, err := EncodeResponse(&fantasy.Response{Info: fantasy.ResponseInfo{Model: "gpt-x"}, Finish: fantasy.FinishStop, Message: fantasy.Message{Parts: []fantasy.Part{p}}}, EncodeOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(body, []byte("encrypted_content")) || bytes.Contains(body, []byte("rs_foreign")) {
				t.Errorf("foreign reasoning reached the wire: %s", body)
			}
			if name == "nil" {
				if bytes.Contains(body, []byte(`"type":"reasoning"`)) {
					t.Errorf("reasoning part with no reasoning wrote an item: %s", body)
				}
				return
			}
			if !bytes.Contains(body, []byte(`"text":"think"`)) {
				t.Errorf("text-only reasoning lost its text: %s", body)
			}
		})
	}
}

// TestServerStreamProviderPartEndNilProvider: a provider part's end without
// its Provider is a bad event, not a panic.
func TestServerStreamProviderPartEndNilProvider(t *testing.T) {
	e := NewStreamEncoder(io.Discard, EncodeOptions{Model: "gpt-x"})
	producer := fantasy.ProducerOf("responses", "gpt-x")
	if err := e.Event(fantasy.Event{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartProvider,
		Provider: &fantasy.ProviderBlock{Producer: producer, Type: "web_search_call", Data: jsontext.Value(`{"type":"web_search_call","id":"ws_1","status":"completed"}`)}}}); err != nil {
		t.Fatal(err)
	}
	err := e.Event(fantasy.Event{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartProvider}})
	if fantasy.KindOf(err) != fantasy.ErrInvalidRequest {
		t.Fatalf("nil Provider at part end: %v, want invalid request", err)
	}
}

// TestDecodeRequestRejectsRepeatedNamesInRawValues: every raw value the
// decoder keeps is something the encoder writes verbatim, and the encoder
// refuses repeated member names, so the decoder refuses them too.
func TestDecodeRequestRejectsRepeatedNamesInRawValues(t *testing.T) {
	for _, tc := range []struct{ body, param string }{
		{`{"model":"m","input":"hi","tools":[{"type":"function","name":"f","parameters":{"a":1,"a":2}}]}`, "tools[0].parameters"},
		{`{"model":"m","input":"hi","tools":[{"type":"function","name":"f","parameters":{"a":1,"\u0061":2}}]}`, "tools[0].parameters"},
		{`{"model":"m","input":"hi","text":{"format":{"type":"json_schema","name":"o","schema":{"a":1,"a":2}}}}`, "text.format.schema"},
		{`{"model":"m","input":"hi","tools":[{"type":"web_search","filters":{"a":1,"a":2}},{"type":"function","name":"f"}]}`, "tools[0].filters"},
		{`{"model":"m","input":"hi","tools":[{"type":"web_search","filters":{"a":1,"a":2}}]}`, "tools[0].filters"},
		{`{"model":"m","input":"hi","tools":[{"type":"function","name":"f","x":{"a":1,"a":2}}]}`, "tools[0].x"},
		{`{"model":"m","input":"hi","tools":[{"type":"function","name":"f","name":"g"}]}`, "tools[0].name"},
		{`{"model":"m","input":"hi","tools":[{"type":"function","name":"f","parameters":{"type":"object"}},{"type":"function","name":"g","x":{"a":1,"a":2}}]}`, "tools[1].x"},
	} {
		if got := invalidParam(t, tc.body); got != tc.param {
			t.Errorf("%s: param %q, want %q", tc.body, got, tc.param)
		}
	}
	// What is accepted re-encodes under the strict encoder.
	for _, body := range []string{
		`{"model":"m","input":"hi","tools":[{"type":"function","name":"f","parameters":{"a":1}}]}`,
		`{"model":"m","input":"hi","tools":[{"type":"web_search","filters":{"a":1}}]}`,
		`{"model":"m","input":"hi","text":{"format":{"type":"json_schema","name":"o","schema":{"a":1}}}}`,
	} {
		req, err := decodeReq([]byte(body))
		if err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		if _, err := json.Marshal(encodeWire(t, req)); err != nil {
			t.Errorf("%s: strict encoder refuses: %v", body, err)
		}
	}
}

// TestDecodeRequestRejectsTopLevelDuplicates: a repeated top-level member
// name is rejected, not merged: merging would keep both instructions, both
// inputs or both tools lists.
func TestDecodeRequestRejectsTopLevelDuplicates(t *testing.T) {
	for _, tc := range []struct{ body, param string }{
		{`{"model":"m","input":"a","input":"b"}`, "input"},
		{`{"model":"m","input":[{"role":"user","content":"a"}],"input":[{"role":"user","content":"b"}]}`, "input"},
		{`{"model":"m","input":"hi","instructions":"x","instructions":"y"}`, "instructions"},
		{`{"model":"m","input":"hi","tools":[{"type":"function","name":"f"}],"tools":[{"type":"function","name":"g"}]}`, "tools"},
		{`{"model":"m","input":"hi","include":["a"],"include":[]}`, "include"},
		{`{"model":"a","model":"b","input":"hi"}`, "model"},
		{`{"model":"m","input":"hi","unknown":1,"unknown":2}`, "unknown"},
		{`{"model":"m","input":"hi","temperature":0.5,"temperature":1}`, "temperature"},
		{`{"model":"m","input":"hi","tools":[{"type":"function","name":"f"}],"tool_choice":"auto","tool_choice":null}`, "tool_choice"},
		{`{"model":"m","input":"hi","x":"\u0078","x":"y"}`, "x"},
	} {
		if got := invalidParam(t, tc.body); got != tc.param {
			t.Errorf("%s: param %q, want %q", tc.body, got, tc.param)
		}
	}
	// An escaped member name that appears once is not a duplicate.
	if _, err := decodeReq([]byte(`{"model":"m","input":"hi","x":"\u0078"}`)); err != nil {
		t.Errorf("single escaped name rejected: %v", err)
	}
}

// TestServerStreamStickyAfterFinish: after response.completed the encoder is
// done; every later call fails and writes nothing.
func TestServerStreamStickyAfterFinish(t *testing.T) {
	var out strings.Builder
	e := NewStreamEncoder(&out, EncodeOptions{Model: "gpt-x"})
	for _, ev := range []fantasy.Event{
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventTextDelta, Index: 0, Delta: "hi"},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "hi"}},
	} {
		if err := e.Event(ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.Event(fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop}); err != nil {
		t.Fatal(err)
	}
	n := out.Len()
	for name, call := range map[string]func() error{
		"start": func() error {
			return e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "gpt-x"}})
		},
		"event": func() error { return e.Event(fantasy.Event{Kind: fantasy.EventTextDelta, Index: 0, Delta: "LATE"}) },
		"part": func() error {
			return e.Event(fantasy.Event{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartText}})
		},
		"finish": func() error { return e.Event(fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishLength}) },
		"fail":   func() error { return e.Fail(errors.New("late failure")) },
	} {
		if err := call(); err == nil {
			t.Errorf("%s after Finish: accepted", name)
		}
	}
	if out.Len() != n {
		t.Errorf("wrote %d bytes after Finish:\n%s", out.Len()-n, out.String()[n:])
	}
}

// TestServerStreamStartTwiceKeepsIdentity: once response.created is out, the
// id and model it announced cannot change.
func TestServerStreamStartTwiceKeepsIdentity(t *testing.T) {
	var out strings.Builder
	e := NewStreamEncoder(&out, EncodeOptions{})
	if err := e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "resp_1", Model: "gpt-x"}}); err != nil {
		t.Fatal(err)
	}
	if err := e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "resp_2", Model: "gpt-other"}}); err != nil {
		t.Fatal(err)
	}
	if err := e.Event(fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop}); err != nil {
		t.Fatal(err)
	}
	wire := out.String()
	if strings.Contains(wire, "resp_2") || strings.Contains(wire, "gpt-other") {
		t.Errorf("a second Start changed the response identity:\n%s", wire)
	}
	if strings.Count(wire, `"id":"resp_1"`) != 3 || strings.Count(wire, `"model":"gpt-x"`) != 3 {
		t.Errorf("identity not stable across created, in_progress, completed:\n%s", wire)
	}
}

// TestServerStreamReasoningSummaryIndex: reasoning summary done events carry
// summary_index, not content_index.
func TestServerStreamReasoningSummaryIndex(t *testing.T) {
	producer := fantasy.ProducerOf(API, "gpt-x")
	events := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "resp_r", Model: "gpt-x"}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Producer: producer}}},
		{Kind: fantasy.EventReasoningDelta, Index: 0, Delta: "think"},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Producer: producer, Text: "think"}}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
	}
	wire, _ := encodeEvents(t, events, EncodeOptions{})
	for _, typ := range []string{EventSummaryTextDone, EventSummaryPartDone} {
		line := eventData(t, wire, typ)
		if !strings.Contains(line, `"summary_index":0`) || strings.Contains(line, `"content_index"`) {
			t.Errorf("%s: %s", typ, line)
		}
	}
}

// eventData is the JSON data of the first event of type typ.
func eventData(t *testing.T, wire []byte, typ string) string {
	t.Helper()
	for _, line := range strings.Split(string(wire), "\n") {
		if d, ok := strings.CutPrefix(line, "data: "); ok && strings.Contains(d, `"type":"`+typ+`"`) {
			return d
		}
	}
	t.Fatalf("no %s event in:\n%s", typ, wire)
	return ""
}

// TestServerStreamAnnotationIndex: annotation_index is the annotation's
// position in the part.
func TestServerStreamAnnotationIndex(t *testing.T) {
	producer := fantasy.ProducerOf(API, "gpt-x")
	var annots []fantasy.Annotation
	for i := range 3 {
		annots = append(annots, fantasy.Annotation{Producer: producer, Type: "url_citation", URL: fmt.Sprintf("https://x/%d", i),
			Raw: jsontext.Value(fmt.Sprintf(`{"type":"url_citation","url":"https://x/%d"}`, i))})
	}
	var out strings.Builder
	e := NewStreamEncoder(&out, EncodeOptions{Model: "gpt-x"})
	for _, ev := range []fantasy.Event{
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventTextDelta, Index: 0, Delta: "ab"},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "ab", Annotations: annots}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
	} {
		if err := e.Event(ev); err != nil {
			t.Fatal(err)
		}
	}
	for i := range annots {
		want := fmt.Sprintf(`"annotation_index":%d`, i)
		if !strings.Contains(out.String(), want) {
			t.Errorf("annotation %d lacks %s:\n%s", i, want, out.String())
		}
	}
}

// TestDecodeRequestRejectsNonPositiveLimits: a zero limit is dropped as
// unset by the client encoder, so the decoder refuses it.
func TestDecodeRequestRejectsNonPositiveLimits(t *testing.T) {
	for _, tc := range []struct{ body, param string }{
		{`{"model":"m","input":"hi","max_output_tokens":0}`, "max_output_tokens"},
		{`{"model":"m","input":"hi","max_output_tokens":-5}`, "max_output_tokens"},
		{`{"model":"m","input":"hi","max_tool_calls":0}`, "max_tool_calls"},
		{`{"model":"m","input":"hi","max_tool_calls":-1}`, "max_tool_calls"},
	} {
		if got := invalidParam(t, tc.body); got != tc.param {
			t.Errorf("%s: param %q, want %q", tc.body, got, tc.param)
		}
	}
	req, err := decodeReq([]byte(`{"model":"m","input":"hi","max_output_tokens":16,"max_tool_calls":3}`))
	if err != nil || req.MaxTokens != 16 {
		t.Fatalf("positive limits: %v %+v", err, req)
	}
}

// TestDecodeRequestToolOutputFiles: a function_call_output may carry files,
// which the client converter sends in a user message after it; decode and
// re-encode is a fixed point.
func TestDecodeRequestToolOutputFiles(t *testing.T) {
	for _, body := range []string{
		`{"model":"m","input":[{"role":"user","content":"hi"},{"type":"function_call","call_id":"c","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"c","output":[{"type":"input_text","text":"ok"},{"type":"input_image","image_url":"https://x/a.png"}]}]}`,
		`{"model":"m","input":[{"role":"user","content":"hi"},{"type":"function_call","call_id":"c","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"c","output":[{"type":"input_file","file_data":"data:application/pdf;base64,YQ==","filename":"a.pdf"}]}]}`,
		`{"model":"m","input":[{"role":"user","content":"hi"},{"type":"function_call","call_id":"c","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"c","output":[{"type":"input_image","image_url":"https://x/a.png"}]}]}`,
	} {
		req, err := decodeReq([]byte(body))
		if err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		once := encodeWire(t, req)
		again, err := decodeReq(once)
		if err != nil {
			t.Fatalf("re-decode %s: %v", once, err)
		}
		twice := encodeWire(t, again)
		if string(once) != string(twice) {
			t.Errorf("not a fixed point\nin   %s\nonce %s\ntwice %s", body, once, twice)
		}
	}
}

// TestDecodeRequestFileDetailAndFilename: image detail and a fetched file's
// filename are carried both ways; file_data without a filename (which the
// client invents) is rejected rather than given a name.
func TestDecodeRequestFileDetailAndFilename(t *testing.T) {
	body := `{"model":"m","input":[{"role":"user","content":[{"type":"input_image","image_url":"https://x/a.png","detail":"high"},{"type":"input_file","file_url":"https://x/a.pdf","filename":"a.pdf"},{"type":"input_file","file_data":"data:application/pdf;base64,YQ==","filename":"b.pdf"}]}]}`
	req, err := decodeReq([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	wire := string(encodeWire(t, req))
	for _, want := range []string{`"detail":"high"`, `"file_url":"https://x/a.pdf","filename":"a.pdf"`, `"file_data":"data:application/pdf;base64,YQ==","filename":"b.pdf"`} {
		if !strings.Contains(wire, want) {
			t.Errorf("re-encode lacks %s: %s", want, wire)
		}
	}
	if got := invalidParam(t, `{"model":"m","input":[{"role":"user","content":[{"type":"input_file","file_data":"data:application/pdf;base64,YQ=="}]}]}`); got != "input[0].content[0].filename" {
		t.Errorf("file_data without filename: param %q", got)
	}
}

// TestDecodeRequestInstructionsFirst: instructions lead Request.System
// whatever its position in the JSON, so the re-encoded string is stable.
func TestDecodeRequestInstructionsFirst(t *testing.T) {
	before := `{"model":"m","instructions":"i","input":[{"role":"developer","content":"d"},{"role":"system","content":"s"},{"role":"user","content":"hi"}]}`
	after := `{"model":"m","input":[{"role":"developer","content":"d"},{"role":"system","content":"s"},{"role":"user","content":"hi"}],"instructions":"i"}`
	var want []byte
	for _, body := range []string{before, after} {
		req, err := decodeReq([]byte(body))
		if err != nil {
			t.Fatal(err)
		}
		if req.System[0].Text != "i" || req.System[1].Text != "d" || req.System[2].Text != "s" {
			t.Errorf("%s: system %+v", body, req.System)
		}
		wire := encodeWire(t, req)
		if !strings.Contains(string(wire), `"instructions":"i\n\nd\n\ns"`) {
			t.Errorf("%s: wire %s", body, wire)
		}
		if want == nil {
			want = wire
		} else if !bytes.Equal(want, wire) {
			t.Errorf("instructions placement changed the re-encoded body:\n%s\n%s", want, wire)
		}
	}
}

// TestServerStreamGeneratedItemIDs: every output item has an id: fc_ for a
// tool call and rs_ for reasoning that came without one.
func TestServerStreamGeneratedItemIDs(t *testing.T) {
	producer := fantasy.ProducerOf(API, "gpt-x")
	events := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "resp_ids", Model: "gpt-x"}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Producer: producer, Encrypted: []byte("enc")}}},
		{Kind: fantasy.EventReasoningDelta, Index: 0, Delta: "t"},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Producer: producer, Text: "t", Encrypted: []byte("enc")}}},
		{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "call_1", Name: "f"}}},
		{Kind: fantasy.EventPartEnd, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "call_1", Name: "f", Input: jsontext.Value(`{}`)}}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishToolCalls},
	}
	wire, _ := encodeEvents(t, events, EncodeOptions{})
	for _, typ := range []string{EventItemAdded, EventItemDone} {
		for _, line := range dataLines(t, wire, typ) {
			if !strings.Contains(line, `"id":"rs_`) && !strings.Contains(line, `"id":"fc_`) {
				t.Errorf("%s item lacks a generated id: %s", typ, line)
			}
		}
	}
	// A whole reply generates them too.
	body, err := EncodeResponse(&fantasy.Response{Info: fantasy.ResponseInfo{Model: "gpt-x"}, Finish: fantasy.FinishToolCalls, Message: fantasy.Message{Parts: []fantasy.Part{
		{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Producer: producer, Text: "t", Encrypted: []byte("enc")}},
		{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "call_1", Name: "f", Input: jsontext.Value(`{}`)}},
	}}}, EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(body, []byte(`"id":"rs_`)) || !bytes.Contains(body, []byte(`"id":"fc_`)) {
		t.Errorf("EncodeResponse lacks generated ids: %s", body)
	}
}

// dataLines is every JSON data line of the named event type.
func dataLines(t *testing.T, wire []byte, typ string) []string {
	t.Helper()
	var out []string
	for _, line := range strings.Split(string(wire), "\n") {
		if d, ok := strings.CutPrefix(line, "data: "); ok && strings.Contains(d, `"type":"`+typ+`"`) {
			out = append(out, d)
		}
	}
	if len(out) == 0 {
		t.Fatalf("no %s events in:\n%s", typ, wire)
	}
	return out
}

// TestServerStreamAnnotationsOnce: annotations present at both the part's
// start and its end are written once, taking the end's.
func TestServerStreamAnnotationsOnce(t *testing.T) {
	producer := fantasy.ProducerOf(API, "gpt-x")
	a := fantasy.Annotation{Producer: producer, Type: "url_citation", URL: "https://x", Raw: jsontext.Value(`{"type":"url_citation","url":"https://x","start_index":0,"end_index":2}`)}
	var out strings.Builder
	e := NewStreamEncoder(&out, EncodeOptions{Model: "gpt-x"})
	for _, ev := range []fantasy.Event{
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText, Annotations: []fantasy.Annotation{a}}},
		{Kind: fantasy.EventTextDelta, Index: 0, Delta: "x"},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "x", Annotations: []fantasy.Annotation{a}}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
	} {
		if err := e.Event(ev); err != nil {
			t.Fatal(err)
		}
	}
	if n := strings.Count(out.String(), `"type":"`+EventAnnotationAdded+`"`); n != 1 {
		t.Errorf("%d annotation.added events, want 1:\n%s", n, out.String())
	}
	if n := strings.Count(out.String(), `"annotation":{"type":"url_citation"`); n != 1 {
		t.Errorf("annotation carried %d times, want 1:\n%s", n, out.String())
	}
}

// TestServerStreamInvalidAnnotationIsSticky: an annotation whose raw JSON is
// not JSON fails the part with an invalid-request error naming the event, and
// the encoder refuses to finish a response missing the part.
func TestServerStreamInvalidAnnotationIsSticky(t *testing.T) {
	producer := fantasy.ProducerOf(API, "gpt-x")
	bad := fantasy.Annotation{Producer: producer, Type: "url_citation", Raw: jsontext.Value(`{"type":"url_citation","start_index":0"}`)}
	var out strings.Builder
	e := NewStreamEncoder(&out, EncodeOptions{Model: "gpt-x"})
	_ = e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "gpt-x"}})
	_ = e.Event(fantasy.Event{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}})
	_ = e.Event(fantasy.Event{Kind: fantasy.EventTextDelta, Index: 0, Delta: "hi"})
	err := e.Event(fantasy.Event{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "hi", Annotations: []fantasy.Annotation{bad}}})
	if fantasy.KindOf(err) != fantasy.ErrInvalidRequest {
		t.Fatalf("invalid annotation: %v, want invalid request", err)
	}
	var fe *fantasy.Error
	if errors.As(err, &fe) && !strings.Contains(fe.Message+fe.Param, "annotation") {
		t.Errorf("error does not name the event: %v", err)
	}
	n := out.Len()
	if err := e.Event(fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop}); err == nil {
		t.Errorf("Finish after the failed part: accepted")
	}
	if strings.Contains(out.String()[n:], "response.completed") || strings.Contains(out.String()[n:], "response.incomplete") {
		t.Errorf("Finish wrote a terminal response:\n%s", out.String()[n:])
	}
	if out.Len() != n {
		t.Errorf("Finish wrote after the failed part:\n%s", out.String()[n:])
	}
	// Fail still ends the broken stream, once.
	if ferr := e.Fail(err); ferr != nil {
		t.Fatalf("Fail after an invalid annotation: %v", ferr)
	}
	if !strings.Contains(out.String()[n:], `"type":"response.failed"`) {
		t.Errorf("no response.failed:\n%s", out.String()[n:])
	}
	n = out.Len()
	if e.Fail(err) == nil || e.Event(fantasy.Event{Kind: fantasy.EventFinish}) == nil || out.Len() != n {
		t.Errorf("the stream did not end with Fail:\n%s", out.String()[n:])
	}
}

// TestServerStreamDeltaKindMismatch: a delta whose kind contradicts its
// part's kind is refused, never written under the wrong item.
func TestServerStreamDeltaKindMismatch(t *testing.T) {
	for name, tc := range map[string]struct {
		start *fantasy.Part
		delta fantasy.EventKind
	}{
		"arguments on text":   {&fantasy.Part{Kind: fantasy.PartText}, fantasy.EventToolInputDelta},
		"text on reasoning":   {&fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Producer: fantasy.ProducerOf(API, "gpt-x")}}, fantasy.EventTextDelta},
		"reasoning on call":   {&fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "c", Name: "f"}}, fantasy.EventReasoningDelta},
		"arguments on reason": {&fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Producer: fantasy.ProducerOf(API, "gpt-x")}}, fantasy.EventToolInputDelta},
	} {
		t.Run(name, func(t *testing.T) {
			var out strings.Builder
			e := NewStreamEncoder(&out, EncodeOptions{Model: "gpt-x"})
			_ = e.Event(fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "gpt-x"}})
			if err := e.Event(fantasy.Event{Kind: fantasy.EventPartStart, Index: 0, Part: tc.start}); err != nil {
				t.Fatal(err)
			}
			err := e.Event(fantasy.Event{Kind: tc.delta, Index: 0, Delta: `{"a":1}`})
			if fantasy.KindOf(err) != fantasy.ErrInvalidRequest {
				t.Fatalf("mismatched delta: %v, want invalid request", err)
			}
			if strings.Contains(out.String(), EventArgumentsDelta) || strings.Contains(out.String(), EventSummaryTextDelta) || strings.Contains(out.String(), EventTextDelta) {
				t.Errorf("mismatched delta written:\n%s", out.String())
			}
		})
	}
}

// TestEncodeErrorTimeoutUnknownFilter: the timeout's type and code say
// server_error (the table the client maps), an unknown error has the
// server_error code, and an empty message describes its kind.
func TestEncodeErrorTimeoutUnknownFilter(t *testing.T) {
	status, _, body := EncodeError(fmt.Errorf("call: %w", context.DeadlineExceeded))
	if status != 504 {
		t.Fatalf("deadline: status %d", status)
	}
	wire := parseError(body)
	if wire.Type != "server_error" || wire.Code != "server_error" || wire.Message != "upstream request timed out" {
		t.Errorf("deadline body: %s", body)
	}
	_, _, body = EncodeError(&fantasy.Error{Kind: fantasy.ErrUnknown, Message: "boom"})
	if wire = parseError(body); wire.Code != "server_error" || wire.Type != "server_error" {
		t.Errorf("unknown body: %s", body)
	}
	_, _, body = EncodeError(&fantasy.Error{Kind: fantasy.ErrContentFilter})
	if wire = parseError(body); wire.Message == "" || wire.Message == "invalid request error" || !strings.Contains(strings.ReplaceAll(wire.Message, " ", ""), "contentfilter") {
		t.Errorf("content filter body: %s", body)
	}
}

// TestDecodeRequestReasoningTextReencodesAsSummary: gpt-oss reasoning_text
// content decodes to Reasoning.Text and re-encodes as summary_text. It is a
// loss only for a server that replays the raw content field, which is why
// the pinned-loss table documents it.
func TestDecodeRequestReasoningTextReencodesAsSummary(t *testing.T) {
	body := `{"model":"m","input":[{"role":"user","content":"hi"},{"type":"reasoning","id":"rs_1","content":[{"type":"reasoning_text","text":"t"}],"encrypted_content":"ZW5j"}]}`
	req, err := decodeReq([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if r := req.Messages[1].Parts[0].Reasoning; r == nil || r.Text != "t" || string(r.Encrypted) != "ZW5j" {
		t.Fatalf("reasoning: %+v", r)
	}
	wire := string(encodeWire(t, req))
	if strings.Contains(wire, "reasoning_text") || !strings.Contains(wire, `"summary":[{"type":"summary_text","text":"t"}]`) {
		t.Errorf("reasoning_text not re-encoded as summary_text: %s", wire)
	}
}

// TestFinishUnknownIsIncomplete: a finish of no known reason is not reported
// as a finished turn, and a client reads it back as unknown.
func TestFinishUnknownIsIncomplete(t *testing.T) {
	text := fantasy.TextPart("hi")
	whole, err := EncodeResponse(&fantasy.Response{Message: fantasy.Message{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{text}}, Finish: fantasy.FinishUnknown}, EncodeOptions{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	stream, _ := encodeEvents(t, []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: "m"}},
		{Kind: fantasy.EventPartStart, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventTextDelta, Delta: "hi"},
		{Kind: fantasy.EventPartEnd, Part: &text},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishUnknown},
	}, EncodeOptions{})
	if !strings.Contains(string(stream), `"type":"response.incomplete"`) {
		t.Errorf("no response.incomplete in\n%s", stream)
	}
	for name, body := range map[string][]byte{"stream": []byte(stream), "whole": whole} {
		if !strings.Contains(string(body), `"incomplete_details":{"reason":"unknown"}`) {
			t.Errorf("%s: %s", name, body)
		}
		if got := gather(t, serverEvents(t, body, name == "stream", "m")); got.Finish != fantasy.FinishUnknown || got.Text() != "hi" {
			t.Errorf("%s: finish %v, text %q", name, got.Finish, got.Text())
		}
	}
}

// TestEncodeResponseBadAnnotation: an annotation that is not JSON fails the
// reply, as it does a stream, instead of leaving a broken item in it.
func TestEncodeResponseBadAnnotation(t *testing.T) {
	text := fantasy.TextPart("hi")
	text.Annotations = []fantasy.Annotation{{Producer: fantasy.ProducerOf(API, "m"), Type: "url_citation", Raw: jsontext.Value(`{"type":`)}}
	body, err := EncodeResponse(&fantasy.Response{Message: fantasy.Message{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{text}}, Finish: fantasy.FinishStop}, EncodeOptions{})
	if err == nil {
		t.Errorf("encoded %s", body)
	}
}
