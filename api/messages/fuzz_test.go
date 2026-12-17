package messages

import (
	"bytes"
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
		next, finished := 0, false
		for i, e := range evs {
			if finished {
				t.Fatal("event after finish")
			}
			if i == 0 && e.Kind != fantasy.EventStart {
				t.Fatalf("first event %v", e.Kind)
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
			return // the hand decoder may be more lenient (duplicate names)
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
		g.Delta, g.Error = got.Delta, got.Error
		g.Usage = refUsage{got.Usage.InputTokens, got.Usage.CacheCreationInputTokens, got.Usage.CacheReadInputTokens, got.Usage.OutputTokens}
		if !reflect.DeepEqual(g, ref) {
			t.Fatalf("mismatch on %s\nhand %+v\nref  %+v", data, g, ref)
		}
	})
}
