package messages

import (
	"bytes"
	"charm.land/fantasy/v2/internal/jsonref"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"path/filepath"
	"reflect"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/cassette"
	"charm.land/fantasy/v2/sse"
)

func streamSeeds(f *testing.F) {
	files, _ := filepath.Glob("../../testdata/cassettes/TestAnthropic*/*/*streaming.json")
	for _, p := range files {
		is, _ := cassette.Load(p)
		for i := range is {
			if is[i].IsStream() {
				f.Add(is[i].ResponseBody())
			}
		}
	}
	f.Add([]byte(sseBody(evStart, `{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"a","name":"b"}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{"}}`, evStop)))
	f.Add([]byte(sseBody(`{"type":"error","error":{"type":"api_error","message":"x"}}`)))
}

// FuzzStream checks the stream contract on arbitrary input: an error ends
// the stream, every PartStart has a PartEnd before Finish, indexes are
// dense and Finish is last.
func FuzzStream(f *testing.F) {
	streamSeeds(f)
	f.Fuzz(func(t *testing.T, body []byte) {
		s := &stream{model: "m"}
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
		if err != nil {
			if fantasy.KindOf(err) == fantasy.ErrUnknown {
				if _, ok := err.(*fantasy.Error); !ok {
					t.Fatalf("untyped error %T %v", err, err)
				}
			}
		}
		open := map[int]fantasy.PartKind{}
		next, started, finished := 0, false, false
		for _, e := range evs {
			if finished {
				t.Fatal("event after finish")
			}
			if e.Kind == fantasy.EventKeepalive {
				continue
			}
			if !started {
				if e.Kind != fantasy.EventStart {
					t.Fatalf("first event %v", e.Kind)
				}
				started = true
			}
			switch e.Kind {
			case fantasy.EventPartStart:
				if e.Index != next {
					t.Fatalf("index %d, want %d", e.Index, next)
				}
				next++
				open[e.Index] = e.Part.Kind
			case fantasy.EventTextDelta, fantasy.EventReasoningDelta, fantasy.EventToolInputDelta:
				if _, ok := open[e.Index]; !ok {
					t.Fatalf("delta for closed part %d", e.Index)
				}
			case fantasy.EventPartEnd:
				if k, ok := open[e.Index]; !ok || k != e.Part.Kind {
					t.Fatalf("end for part %d not open as %v", e.Index, e.Part.Kind)
				}
				delete(open, e.Index)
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
	})
}

// Reflective twins of the decoded shape, for a differential check of the
// hand-written decoder.
type (
	refUsage struct {
		InputTokens              int64 `json:"input_tokens"`
		CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
		CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
		OutputTokens             int64 `json:"output_tokens"`
	}
	refEvent struct {
		Type    string `json:"type"`
		Index   int    `json:"index"`
		Message struct {
			ID    string   `json:"id"`
			Type  string   `json:"type"`
			Role  string   `json:"role"`
			Model string   `json:"model"`
			Usage refUsage `json:"usage"`
		} `json:"message"`
		ContentBlock struct {
			Type      string `json:"type"`
			Text      string `json:"text"`
			Thinking  string `json:"thinking"`
			Signature string `json:"signature"`
			Data      string `json:"data"`
			ID        string `json:"id"`
			Name      string `json:"name"`
		} `json:"content_block"`
		Delta Delta       `json:"delta"`
		Usage refUsage    `json:"usage"`
		Error ErrorDetail `json:"error"`
	}
)

func FuzzStreamEvent(f *testing.F) {
	for _, s := range []string{evStart, evStop,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"h\u00e9\n"}}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"t","name":"n","input":{}}}`,
		`{"type":"content_block_start","index":2,"content_block":{"type":"server_tool_use","id":"s","name":"web_search","input":{}}}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":3}}`,
		`{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		var ref refEvent
		refErr := json.Unmarshal(data, &ref, json.RejectUnknownMembers(false))
		var dec eventDecoder
		var got StreamEvent
		err := dec.decode(data, &got)
		if refErr != nil {
			// Both directions: the hand decoder must reject what the
			// reference rejects. Its one documented leniency is duplicate
			// names (AllowDuplicateNames), so what the reference accepts
			// with them allowed is the most the hand decoder may accept.
			var dup refEvent
			dupErr := json.Unmarshal(data, &dup, jsontext.AllowDuplicateNames(true), json.RejectUnknownMembers(false))
			if dupErr == nil && err != nil {
				t.Fatalf("reference ok with duplicate names allowed, hand decoder failed: %v\n%s", err, data)
			}
			if dupErr != nil && err == nil {
				// One documented leniency: an integer field also takes a
				// whole number written as a float or with an exponent
				// (0.0, 1e3), because proxies send them. Rewriting those
				// spellings must make the reference accept, and must not
				// change what the hand decoder reads.
				norm, nerr := jsonref.WholeNumbers(data)
				if nerr != nil {
					t.Fatalf("reference rejects (%v), hand decoder accepts, and no whole-number reading explains it: %v\n%s", refErr, nerr, data)
				}
				var wref refEvent
				if werr := json.Unmarshal(norm, &wref, json.RejectUnknownMembers(false)); werr != nil {
					t.Fatalf("reference still rejects the whole-number form (%v): %v\n%s -> %s", werr, refErr, data, norm)
				}
				var wgot StreamEvent
				var wdec eventDecoder
				if werr := wdec.decode(norm, &wgot); werr != nil {
					t.Fatalf("hand decoder accepted %s but not its whole-number form %s: %v", data, norm, werr)
				}
				if string(mustJSON(wgot)) != string(mustJSON(got)) {
					t.Fatalf("rewriting number spellings changed the result:\n%s -> %s\n%s -> %s", data, mustJSON(got), norm, mustJSON(wgot))
				}
				return
			}
			return
		}
		if err != nil {
			t.Fatalf("reflective ok, hand decoder failed: %v\n%s", err, data)
		}
		var g refEvent
		g.Type, g.Index = got.Type, got.Index
		g.Message.ID, g.Message.Type, g.Message.Role, g.Message.Model = got.Message.ID, got.Message.Type, got.Message.Role, got.Message.Model
		g.Message.Usage = refUsage{got.Message.Usage.InputTokens, got.Message.Usage.CacheCreationInputTokens, got.Message.Usage.CacheReadInputTokens, got.Message.Usage.OutputTokens}
		cb := got.ContentBlock
		g.ContentBlock.Type, g.ContentBlock.Text, g.ContentBlock.Thinking, g.ContentBlock.Signature = cb.Type, cb.Text, cb.Thinking, cb.Signature
		g.ContentBlock.Data, g.ContentBlock.ID, g.ContentBlock.Name = cb.Data, cb.ID, cb.Name
		if cb.Raw != nil {
			// Opaque blocks keep only their type and verbatim JSON.
			var raw struct {
				ContentBlock jsontext.Value `json:"content_block"`
			}
			if json.Unmarshal(data, &raw) != nil || !opaque(cb.Type) || !semanticEqual(t, cb.Raw, raw.ContentBlock) {
				t.Fatalf("raw %s for %s", cb.Raw, data)
			}
			ref.ContentBlock = struct {
				Type      string `json:"type"`
				Text      string `json:"text"`
				Thinking  string `json:"thinking"`
				Signature string `json:"signature"`
				Data      string `json:"data"`
				ID        string `json:"id"`
				Name      string `json:"name"`
			}{Type: ref.ContentBlock.Type}
		}
		got.Delta.infoExtra = nil // bounded ResponseInfo capture, not wire state
		g.Delta, g.Error = got.Delta, got.Error
		g.Usage = refUsage{got.Usage.InputTokens, got.Usage.CacheCreationInputTokens, got.Usage.CacheReadInputTokens, got.Usage.OutputTokens}
		if !reflect.DeepEqual(g, ref) {
			t.Fatalf("mismatch on %s\nhand %+v\nref  %+v", data, g, ref)
		}
	})
}

// refBlock and refResponse mirror the wire types without their decoders,
// so reflective v2 decoding is the oracle for the hand-written ones.
type (
	refBlock struct {
		Type         string                    `json:"type"`
		Text         string                    `json:"text,omitzero"`
		Source       *Source                   `json:"source,omitzero"`
		Title        string                    `json:"title,omitzero"`
		Context      string                    `json:"context,omitzero"`
		Thinking     string                    `json:"thinking,omitzero"`
		Signature    string                    `json:"signature,omitzero"`
		Data         string                    `json:"data,omitzero"`
		ID           string                    `json:"id,omitzero"`
		Name         string                    `json:"name,omitzero"`
		Input        jsontext.Value            `json:"input,omitzero"`
		ToolUseID    string                    `json:"tool_use_id,omitzero"`
		Content      []refBlock                `json:"content,omitzero"`
		IsError      bool                      `json:"is_error,omitzero"`
		CacheControl *CacheControl             `json:"cache_control,omitzero"`
		Extra        map[string]jsontext.Value `json:",embed"`
	}
	refResponse struct {
		ID           string                    `json:"id"`
		Type         string                    `json:"type"`
		Role         string                    `json:"role"`
		Model        string                    `json:"model"`
		Content      []refBlock                `json:"content"`
		StopReason   string                    `json:"stop_reason,omitzero"`
		StopSequence string                    `json:"stop_sequence,omitzero"`
		Usage        Usage                     `json:"usage"`
		Extra        map[string]jsontext.Value `json:",embed"`
	}
)

// toRef converts a decoded block to the oracle's shape; opaque blocks are
// decoded from their Raw JSON, which must hold everything.
func toRef(t *testing.T, b ContentBlock) refBlock {
	if b.Raw != nil {
		var r refBlock
		if err := json.Unmarshal(b.Raw, &r); err != nil {
			t.Fatalf("raw %s: %v", b.Raw, err)
		}
		if !opaque(r.Type) || r.Type != b.Type {
			t.Fatalf("type %q kept raw as %q", r.Type, b.Type)
		}
		return r
	}
	r := refBlock{Type: b.Type, Text: b.Text, Source: b.Source, Title: b.Title, Context: b.Context, Thinking: b.Thinking,
		Signature: b.Signature, Data: b.Data, ID: b.ID, Name: b.Name, Input: b.Input, ToolUseID: b.ToolUseID,
		IsError: b.IsError, CacheControl: b.CacheControl, Extra: b.Extra}
	if b.Content != nil {
		r.Content = []refBlock{}
	}
	for _, c := range b.Content {
		r.Content = append(r.Content, toRef(t, c))
	}
	return r
}

// canonAny marshals v deterministically, so equal values compare equal.
func canonAny(v any) string {
	b, _ := json.Marshal(v, json.Deterministic(true))
	return string(b)
}

func FuzzResponse(f *testing.F) {
	files, _ := filepath.Glob("../../testdata/cassettes/TestAnthropic*/*.json")
	more, _ := filepath.Glob("../../testdata/cassettes/TestAnthropic*/*/*.json")
	for _, p := range append(files, more...) {
		is, _ := cassette.Load(p)
		for i := range is {
			if !is[i].IsStream() {
				f.Add(is[i].ResponseBody())
			}
		}
	}
	f.Add([]byte(`{"id":"m","content":[{"type":"tool_result","tool_use_id":"t","is_error":true,"content":[{"type":"text","text":"x","cache_control":{"type":"ephemeral","ttl":"1h"}},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AA==","x":1}},{"type":"mystery","a":[1]}]}],"usage":{"input_tokens":1,"service_tier":"s"},"container":null}`))
	for _, s := range nullCases {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		var ref refResponse
		if json.Unmarshal(data, &ref) != nil {
			return // the hand decoder may be more lenient (string content)
		}
		var got Response
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatalf("reflective ok, hand decoder failed: %v\n%s", err, data)
		}
		g := refResponse{ID: got.ID, Type: got.Type, Role: got.Role, Model: got.Model, StopReason: got.StopReason,
			StopSequence: got.StopSequence, Usage: got.Usage, Extra: got.Extra}
		if got.Content != nil {
			g.Content = []refBlock{}
		}
		for _, b := range got.Content {
			g.Content = append(g.Content, toRef(t, b))
		}
		if a, b := canonAny(g), canonAny(ref); a != b {
			t.Fatalf("mismatch on %s\nhand %s\nref  %s", data, a, b)
		}
	})
}

// nullCases exercise null in every position reflection treats specially.
var nullCases = []string{
	`{"content":[{"type":"tool_use","id":"t","name":"n","input":null}]}`,
	`{"content":[{"type":"image","source":null}]}`,
	`{"content":[null,{"type":"text","text":"x"}]}`,
	`{"content":[{"type":"tool_result","content":null,"cache_control":null,"is_error":null,"x":null}]}`,
	`{"content":null,"usage":null,"stop_reason":null,"extra":null}`,
}

func TestResponseNulls(t *testing.T) {
	var r Response
	if err := json.Unmarshal([]byte(nullCases[0]), &r); err != nil || string(r.Content[0].Input) != "null" {
		t.Fatalf("input null: %q %v", r.Content[0].Input, err)
	}
	if err := json.Unmarshal([]byte(nullCases[1]), &r); err != nil || r.Content[0].Source != nil {
		t.Fatalf("source null: %+v %v", r.Content[0].Source, err)
	}
	if err := json.Unmarshal([]byte(nullCases[2]), &r); err != nil || len(r.Content) != 2 || !reflect.DeepEqual(r.Content[0], ContentBlock{}) {
		t.Fatalf("null element: %+v %v", r.Content, err)
	}
	if err := json.Unmarshal([]byte(nullCases[3]), &r); err != nil || r.Content[0].CacheControl != nil || r.Content[0].Content != nil ||
		string(r.Content[0].Extra["x"]) != "null" {
		t.Fatalf("nested nulls: %+v %v", r.Content[0], err)
	}
	if err := json.Unmarshal([]byte(nullCases[4]), &r); err != nil || r.Content != nil || string(r.Extra["extra"]) != "null" {
		t.Fatalf("top-level nulls: %+v %v", r, err)
	}
	for _, c := range nullCases {
		var ref refResponse
		if err := json.Unmarshal([]byte(c), &ref); err != nil {
			t.Fatalf("oracle rejects %s: %v", c, err)
		}
		var got Response
		json.Unmarshal([]byte(c), &got)
		g := refResponse{Extra: got.Extra, Usage: got.Usage}
		if got.Content != nil {
			g.Content = []refBlock{}
		}
		for _, b := range got.Content {
			g.Content = append(g.Content, toRef(t, b))
		}
		if a, b := canonAny(g), canonAny(ref); a != b {
			t.Errorf("%s\nhand %s\nref  %s", c, a, b)
		}
	}
}
