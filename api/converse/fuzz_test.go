package converse

import (
	"bytes"
	"charm.land/fantasy/v2/internal/jsonref"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"reflect"
	"testing"

	"charm.land/fantasy/v2"
)

var seedEvents = []ev{
	evStart, evMeta,
	{EventContentBlockDelta, `{"contentBlockIndex":0,"delta":{"text":"h\u00e9\n"},"p":"abc"}`},
	{EventContentBlockDelta, `{"contentBlockIndex":0,"delta":{"reasoningContent":{"text":"t","signature":"EoYD+/="}},"p":"x"}`},
	{EventContentBlockDelta, `{"contentBlockIndex":1,"delta":{"reasoningContent":{"redactedContent":"AQID"}}}`},
	{EventContentBlockDelta, `{"contentBlockIndex":1,"delta":{"toolUse":{"input":"{\"a\": 2"}}}`},
	{EventContentBlockStart, `{"contentBlockIndex":1,"p":"a","start":{"toolUse":{"name":"add","toolUseId":"tooluse_1","type":"tool_use"}}}`},
	{EventContentBlockStop, `{"contentBlockIndex":1,"p":"abc"}`},
	{EventMessageStop, `{"p":"ab","stopReason":"tool_use","additionalModelResponseFields":{"stop_sequence":null}}`},
	{EventMetadata, `{"usage":{"inputTokens":8,"outputTokens":4,"totalTokens":9013,"cacheReadInputTokens":9001,"cacheWriteInputTokens":0,"cacheDetails":[{"ttl":"5m","inputTokens":1}]}}`},
}

// FuzzStreamEvent checks the hand-written payload decoder against
// reflective encoding/json/v2 decoding of the same type.
func FuzzStreamEvent(f *testing.F) {
	for _, e := range seedEvents {
		f.Add([]byte(e.data))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		var ref StreamEvent
		refErr := json.Unmarshal(data, &ref)
		var dec eventDecoder
		var got StreamEvent
		err := dec.decode(EventContentBlockDelta, data, &got)
		if refErr != nil {
			// Both directions: the hand decoder must reject what the
			// reference rejects, except duplicate names, which it takes
			// (AllowDuplicateNames).
			var dup StreamEvent
			dupErr := json.Unmarshal(data, &dup, jsontext.AllowDuplicateNames(true))
			if dupErr == nil && err != nil {
				t.Fatalf("reference ok with duplicate names allowed, hand decoder failed: %v\n%s", err, data)
			}
			if dupErr != nil && err == nil {
				// One documented leniency: an integer field also takes a
				// whole number written as a float or with an exponent,
				// because proxies send those. Rewriting must satisfy the
				// reference and change nothing the hand decoder reads.
				wholeNumbers(t, data, refErr, func(b []byte) (any, error) {
					var w StreamEvent
					var wd eventDecoder
					return w, wd.decode(EventContentBlockDelta, b, &w)
				}, func(a, b any) bool { return reflect.DeepEqual(a, b) })
				return
			}
			return
		}
		if err != nil {
			t.Fatalf("reflective ok, hand decoder failed: %v\n%s", err, data)
		}
		got.Type, got.Delta.kind, got.infoExtra = "", 0, nil
		// The hand decoder skips padding and members it does not use;
		// infoExtra is the bounded ResponseInfo capture, not wire state.
		ref.Start.ToolUse.Type = got.Start.ToolUse.Type
		if !reflect.DeepEqual(got, ref) {
			t.Fatalf("mismatch for %s\n got %+v\nwant %+v", data, got, ref)
		}
	})
}

// FuzzStream checks the stream contract on arbitrary event sequences: an
// error ends the stream, every PartStart has a PartEnd before Finish,
// indexes are dense and Finish is last.
func FuzzStream(f *testing.F) {
	var all []byte
	for _, e := range seedEvents {
		all = append(all, packEvent(e)...)
	}
	f.Add(all)
	f.Add(packEvent(evStart))
	f.Fuzz(func(t *testing.T, body []byte) {
		src := &source{evs: unpackEvents(body)}
		var evs []fantasy.Event
		var err error
		(&stream{model: "m"}).run(src, func(e fantasy.Event, e2 error) bool {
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
			if _, ok := err.(*fantasy.Error); !ok {
				t.Fatalf("untyped error %T %v", err, err)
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
				if tc := e.Part.ToolCall; tc != nil && !tc.Input.IsValid() {
					t.Fatalf("tool input %q is not JSON", tc.Input)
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

// packEvent encodes an event as type, NUL, data, NUL so the fuzzer can
// splice sequences.
func packEvent(e ev) []byte { return []byte(e.typ + "\x00" + e.data + "\x00") }

func unpackEvents(b []byte) []ev {
	parts := bytes.Split(b, []byte{0})
	var out []ev
	for i := 0; i+1 < len(parts); i += 2 {
		out = append(out, ev{string(parts[i]), string(parts[i+1])})
	}
	return out
}

// wholeNumbers proves that the only reason the reference rejected data was
// a whole number spelled as a float or with an exponent, and that the hand
// decoder reads the same value either way.
func wholeNumbers(t *testing.T, data []byte, refErr error, decode func([]byte) (any, error), same func(any, any) bool) {
	t.Helper()
	norm, err := jsonref.WholeNumbers(data)
	if err != nil {
		t.Fatalf("reference rejects (%v), hand decoder accepts, and no whole-number reading explains it: %v\n%s", refErr, err, data)
	}
	var w StreamEvent
	if werr := json.Unmarshal(norm, &w); werr != nil {
		t.Fatalf("reference still rejects the whole-number form (%v): %v\n%s -> %s", werr, refErr, data, norm)
	}
	a, aerr := decode(data)
	b, berr := decode(norm)
	if aerr != nil || berr != nil {
		t.Fatalf("hand decoder disagreed between %s (%v) and %s (%v)", data, aerr, norm, berr)
	}
	if !same(a, b) {
		t.Fatalf("rewriting number spellings changed the result:\n%s -> %+v\n%s -> %+v", data, a, norm, b)
	}
}
