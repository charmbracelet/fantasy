package object

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/fantasytest"
)

type address struct {
	Street string `json:"street"`
	Zip    string `json:"zip"`
}

type profile struct {
	Name    string    `json:"name"`
	Age     int       `json:"age"`
	Active  bool      `json:"active"`
	Tags    []string  `json:"tags"`
	Home    address   `json:"home"`
	Visited []address `json:"visited"`
}

const profileJSON = `{"name":"Alice \"Al\" é","age":30,"active":true,"tags":["x","yy"],"home":{"street":"1 Main","zip":"75001"},"visited":[{"street":"a","zip":"1"},{"street":"b","zip":"2"}]}`

// chunks splits s into pieces of the given sizes, repeating them, at rune
// boundaries.
func chunks(s string, sizes ...int) []string {
	var out []string
	for i, k := 0, 0; i < len(s); k++ {
		n := min(sizes[k%len(sizes)], len(s)-i)
		for i+n < len(s) && !isRuneStart(s[i+n]) {
			n++
		}
		out = append(out, s[i:i+n])
		i += n
	}
	return out
}

func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }

// streamTurn scripts one reply as events, sending reasoning first and the
// reply in the given deltas, as text or as the input of a tool call.
func streamTurn(deltas []string, tool string, finish fantasy.FinishReason) fantasytest.Turn {
	evs := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "s1", Model: "m"}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning}},
		{Kind: fantasy.EventReasoningDelta, Index: 0, Delta: "hmm {"},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: "hmm {", Producer: fantasy.ProducerOf("fake", "m")}}},
	}
	full := strings.Join(deltas, "")
	if tool == "" {
		evs = append(evs, fantasy.Event{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartText}})
		for _, d := range deltas {
			evs = append(evs, fantasy.Event{Kind: fantasy.EventTextDelta, Index: 1, Delta: d})
		}
		evs = append(evs, fantasy.Event{Kind: fantasy.EventPartEnd, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartText, Text: full}})
	} else {
		call := fantasy.ToolCall{ID: "c1", Name: tool}
		evs = append(evs, fantasy.Event{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &call}})
		for _, d := range deltas {
			evs = append(evs, fantasy.Event{Kind: fantasy.EventToolInputDelta, Index: 1, Delta: d})
		}
		call.Input = jsontext.Value(full)
		evs = append(evs, fantasy.Event{Kind: fantasy.EventPartEnd, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &call}})
	}
	u := usage1
	evs = append(evs, fantasy.Event{Kind: fantasy.EventUsage, Usage: &u}, fantasy.Event{Kind: fantasy.EventFinish, Finish: finish})
	return fantasytest.Turn{Events: evs}
}

// wantPartials is the sequence of partial objects a stream of deltas must
// produce, computed with the test oracle: the tree of every prefix,
// consecutive duplicates removed, decoded into T.
func wantPartials[T any](t *testing.T, deltas []string) []T {
	t.Helper()
	var out []T
	var prev []byte
	for i := range deltas {
		tree, ok := partialTree([]byte(strings.Join(deltas[:i+1], "")))
		if !ok {
			continue
		}
		b, err := json.Marshal(tree, json.Deterministic(true))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Equal(b, prev) {
			continue
		}
		prev = b
		var v T
		if err := json.Unmarshal(b, &v); err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	return out
}

func collectPartials[T any](t *testing.T, s *StreamResult[T]) []T {
	t.Helper()
	var out []T
	for p, err := range s.Partial() {
		if err != nil {
			t.Fatalf("partial %d: %v", len(out), err)
		}
		out = append(out, p)
	}
	return out
}

func TestStreamPartials(t *testing.T) {
	var want profile
	if err := json.Unmarshal([]byte(profileJSON), &want); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []Mode{ModeNative, ModeText, ModeTool} {
		for _, sizes := range [][]int{{1}, {3}, {7, 2, 11}, {40}, {len(profileJSON)}} {
			deltas := chunks(profileJSON, sizes...)
			tool := ""
			if mode == ModeTool {
				tool = "object"
			}
			s := Stream[profile](t.Context(), newFake(streamTurn(deltas, tool, fantasy.FinishStop)), Call{Request: template(), Mode: mode})
			got := collectPartials(t, s)
			if w := wantPartials[profile](t, deltas); !reflect.DeepEqual(got, w) {
				t.Errorf("%v %v: %d partials, want %d\n got %+v\nwant %+v", mode, sizes, len(got), len(w), got, w)
			}
			if len(got) == 0 || !reflect.DeepEqual(got[len(got)-1], want) {
				t.Errorf("%v %v: last partial is not the object", mode, sizes)
			}
			res, err := s.Result()
			if err != nil || res.Object.Name != want.Name || !reflect.DeepEqual(res.Object, want) || string(res.Raw) != profileJSON {
				t.Fatalf("%v %v: %+v, %v", mode, sizes, res, err)
			}
			if res.Usage != usage1 || res.Attempts != 1 || res.Info.ID != "s1" {
				t.Errorf("result %+v", res)
			}
		}
	}
}

func TestStreamPartialsGrowAndDedup(t *testing.T) {
	deltas := chunks(`{ "name" : "Bob", "age": 42  , "tags": [ "a" ,  "b" ] ,"active":false }`, 1)
	s := Stream[profile](t.Context(), newFake(streamTurn(deltas, "", fantasy.FinishStop)), Call{Request: template(), Mode: ModeNative})
	var got []profile
	for p, err := range s.Partial() {
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, p)
	}
	// One byte at a time, but a name appears only when its string ends, a
	// number only when a byte after it arrives, and a value is told only
	// when the JSON changed: {"tags":[] and the empty object decode to
	// different Go values (nil and empty), "active":false decodes to the
	// value before it but is new JSON.
	if len(got) != 7 || got[0].Name != "" || got[1].Name != "Bob" || got[1].Age != 0 || got[2].Age != 42 || got[2].Tags != nil || got[3].Tags == nil ||
		!slices.Equal(got[4].Tags, []string{"a"}) || !slices.Equal(got[5].Tags, []string{"a", "b"}) || !reflect.DeepEqual(got[5], got[6]) {
		t.Errorf("partials = %+v", got)
	}
	// The final object has missing required members: Result is the authority.
	if _, err := s.Result(); err == nil || !strings.Contains(err.Error(), "missing required member(s) home, visited") {
		t.Errorf("Result err = %v", err)
	}
}

func TestStreamFencedAndProse(t *testing.T) {
	reply := "Sure, here it is:\n```json\n" + profileJSON + "\n```\nHope that helps!"
	s := Stream[profile](t.Context(), newFake(streamTurn(chunks(reply, 5), "", fantasy.FinishStop)), Call{Request: template(), Mode: ModeText})
	got := collectPartials(t, s)
	if len(got) < 5 || got[len(got)-1].Home.Zip != "75001" {
		t.Errorf("partials through a fence: %d, last %+v", len(got), got[len(got)-1])
	}
	res, err := s.Result()
	if err != nil || res.Object.Age != 30 || string(res.Raw) != profileJSON {
		t.Errorf("Result = %+v, %v (the default repair strips the fence)", res, err)
	}
}

func TestStreamEvents(t *testing.T) {
	deltas := chunks(profileJSON, 9)
	turn := streamTurn(deltas, "", fantasy.FinishStop)
	s := Stream[profile](t.Context(), newFake(turn), Call{Request: template(), Mode: ModeNative})
	var got []fantasy.Event
	for ev, err := range s.Events() {
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, ev)
	}
	if len(got) != len(turn.Events) {
		t.Fatalf("%d events, want %d", len(got), len(turn.Events))
	}
	for i := range got {
		if got[i].Kind != turn.Events[i].Kind || got[i].Delta != turn.Events[i].Delta || got[i].Index != turn.Events[i].Index {
			t.Errorf("event %d = %+v, want %+v", i, got[i], turn.Events[i])
		}
	}
	if res, err := s.Result(); err != nil || res.Object.Name == "" {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestStreamResultAfterEarlyBreak(t *testing.T) {
	s := Stream[profile](t.Context(), newFake(streamTurn(chunks(profileJSON, 6), "", fantasy.FinishStop)), Call{Request: template(), Mode: ModeNative})
	n := 0
	for range s.Partial() {
		if n++; n == 2 {
			break
		}
	}
	res, err := s.Result()
	if err != nil || res.Object.Home.Zip != "75001" || res.Usage != usage1 {
		t.Fatalf("%+v %v", res, err)
	}
	again, err2 := s.Result()
	if again != res || err2 != nil {
		t.Error("a second Result differs")
	}
	for range s.Partial() {
		t.Error("Partial after the end yielded")
	}
}

func TestStreamResultOnly(t *testing.T) {
	s := Stream[person](t.Context(), newFake(toolTurn("object", aliceJSON)), Call{Request: template(), Mode: ModeTool})
	res, err := s.Result()
	if err != nil || res.Object != alice {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestStreamErrors(t *testing.T) {
	t.Run("model error mid-stream", func(t *testing.T) {
		turn := streamTurn(chunks(profileJSON, 10), "", fantasy.FinishStop)
		turn.Events = turn.Events[:8] // cut the stream in the middle of the reply
		turn.Err = &fantasy.Error{Kind: fantasy.ErrOverloaded, Message: "boom"}
		s := Stream[profile](t.Context(), newFake(turn), Call{Request: template(), Mode: ModeNative})
		var parts, errs int
		for _, err := range s.Partial() {
			if err != nil {
				errs++
				continue
			}
			parts++
		}
		if parts == 0 || errs != 1 {
			t.Errorf("%d partials, %d errors", parts, errs)
		}
		res, err := s.Result()
		e := asError(t, err)
		if res != nil || fantasy.KindOf(err) != fantasy.ErrOverloaded || e.Attempts != 1 || !strings.Contains(string(e.Raw), "Alice") && e.Raw != nil {
			t.Errorf("res %v err %v", res, err)
		}
	})
	t.Run("events carry the error", func(t *testing.T) {
		s := Stream[profile](t.Context(), newFake(fantasytest.Turn{Err: &fantasy.Error{Kind: fantasy.ErrAuth, Message: "no"}}), Call{Request: template(), Mode: ModeNative})
		var last error
		for _, err := range s.Events() {
			last = err
		}
		if fantasy.KindOf(last) != fantasy.ErrAuth {
			t.Errorf("Events error = %v", last)
		}
		if _, err := s.Result(); fantasy.KindOf(err) != fantasy.ErrAuth {
			t.Errorf("Result error = %v", err)
		}
	})
	t.Run("unknown member", func(t *testing.T) {
		bad := `{"bogus":{"x":1},` + profileJSON[1:]
		s := Stream[profile](t.Context(), newFake(streamTurn(chunks(bad, 4), "", fantasy.FinishStop)), Call{Request: template(), Mode: ModeNative})
		var errs []error
		var parts int
		for _, err := range s.Partial() {
			if err != nil {
				errs = append(errs, err)
				continue
			}
			parts++
		}
		if len(errs) != 1 || !strings.Contains(errs[0].Error(), `"bogus" is not in the schema`) || parts == 0 {
			t.Errorf("errors %v, %d partials", errs, parts)
		}
		res, err := s.Result()
		if res != nil || err == nil || !strings.Contains(err.Error(), `unknown member "bogus"`) {
			t.Errorf("%v %v", res, err)
		}
	})
	t.Run("type mismatch", func(t *testing.T) {
		// "name" is a string in the schema; a number is refused at its first byte.
		s := Stream[profile](t.Context(), newFake(streamTurn(chunks(`{"name":12,"age":1}`, 3), "", fantasy.FinishStop)), Call{Request: template(), Mode: ModeNative})
		var errs int
		for _, err := range s.Partial() {
			if err != nil {
				errs++
			}
		}
		if errs != 1 {
			t.Errorf("%d errors", errs)
		}
	})
	t.Run("partial that does not decode is told once", func(t *testing.T) {
		// Without a schema in the closer's way, a Go-level mismatch: Age is an int, 1.5 is a number.
		c := Call{Request: template(), Mode: ModeNative, Schema: jsontext.Value(`{"type":"object"}`)}
		s := Stream[profile](t.Context(), newFake(streamTurn(chunks(`{"age":1.5,"name":"abc","active":true,"tags":["a"]}`, 2), "", fantasy.FinishStop)), c)
		var errs int
		var after int
		for _, err := range s.Partial() {
			if err != nil {
				errs++
			} else if errs > 0 {
				after++
			}
		}
		if errs != 1 || after != 0 {
			t.Errorf("%d errors, %d good partials after", errs, after)
		}
	})
	t.Run("unsupported type", func(t *testing.T) {
		s := Stream[chan int](t.Context(), newFake(), Call{Request: template()})
		var n int
		for _, err := range s.Partial() {
			if fantasy.KindOf(err) != fantasy.ErrInvalidRequest {
				t.Errorf("Partial err = %v", err)
			}
			n++
		}
		res, err := s.Result()
		if n != 1 || res != nil || fantasy.KindOf(err) != fantasy.ErrInvalidRequest {
			t.Errorf("%d, %v, %v", n, res, err)
		}
	})
}

func TestStreamRetryAndFallback(t *testing.T) {
	t.Run("retry restarts the partials", func(t *testing.T) {
		bad := streamTurn(chunks(`{"name":"A","age":1}`, 5), "", fantasy.FinishStop)
		good := streamTurn(chunks(profileJSON, 12), "", fantasy.FinishStop)
		s := Stream[profile](t.Context(), newFake(bad, good), Call{Request: template(), Mode: ModeNative, Attempts: 2})
		starts, partials := 0, 0
		for ev, err := range s.Events() {
			if err != nil {
				t.Fatal(err)
			}
			if ev.Kind == fantasy.EventStart {
				starts++
			}
		}
		res, err := s.Result()
		if err != nil || starts != 2 || res.Attempts != 2 || res.Usage != sum(2) || res.Object.Home.Street != "1 Main" {
			t.Fatalf("starts %d, %+v, %v", starts, res, err)
		}
		_ = partials
	})
	t.Run("partials of the second attempt start from the empty object", func(t *testing.T) {
		bad := streamTurn(chunks(`{"name":"Ann"}`, 100), "", fantasy.FinishStop)
		good := streamTurn(chunks(profileJSON, 1000), "", fantasy.FinishStop)
		s := Stream[profile](t.Context(), newFake(bad, good), Call{Request: template(), Mode: ModeNative, Attempts: 2})
		var names []string
		for p, err := range s.Partial() {
			if err != nil {
				t.Fatal(err)
			}
			names = append(names, p.Name)
		}
		if !slices.Equal(names, []string{"Ann", "Alice \"Al\" é"}) {
			t.Errorf("names = %q", names)
		}
	})
	t.Run("auto falls back to the tool", func(t *testing.T) {
		prose := streamTurn([]string{"I would be happy ", "to help."}, "", fantasy.FinishStop)
		tool := streamTurn(chunks(profileJSON, 8), "object", fantasy.FinishToolCalls)
		f := newFake(prose, tool)
		s := Stream[profile](t.Context(), f, Call{Request: template(), Mode: ModeAuto})
		var got []profile
		errs := 0
		for p, err := range s.Partial() {
			if err != nil {
				errs++ // the native attempt's prose, which native mode would not accept
				continue
			}
			got = append(got, p)
		}
		res, err := s.Result()
		if errs != 1 || err != nil || res.Attempts != 2 || len(got) < 4 || got[len(got)-1].Name != res.Object.Name || res.Usage != sum(2) {
			t.Fatalf("%d partials, %+v, %v", len(got), res, err)
		}
		if rs := f.Requests(); len(rs) != 2 || rs[0].Output == nil || rs[1].ToolChoice.Mode != fantasy.ToolNamed {
			t.Error("requests are not native then tool")
		}
	})
}

func TestStreamToolModeIgnoresOtherParts(t *testing.T) {
	// Text and another tool's input mention braces; only the named call is folded.
	other := fantasy.ToolCall{ID: "o", Name: "other"}
	obj := fantasy.ToolCall{ID: "c", Name: "object"}
	evs := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventTextDelta, Index: 0, Delta: `{"name":"WRONG"}`},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText, Text: `{"name":"WRONG"}`}},
		{Kind: fantasy.EventPartStart, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &other}},
		{Kind: fantasy.EventToolInputDelta, Index: 1, Delta: `{"name":"OTHER"}`},
		{Kind: fantasy.EventPartStart, Index: 2, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &obj}},
		{Kind: fantasy.EventToolInputDelta, Index: 2, Delta: `{"name":"Al`},
		{Kind: fantasy.EventToolInputDelta, Index: 1, Delta: `x`},
		{Kind: fantasy.EventToolInputDelta, Index: 2, Delta: `ice","age":30,"city":"Paris"}`},
		{Kind: fantasy.EventPartEnd, Index: 1, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "o", Name: "other", Input: jsontext.Value(`{"name":"OTHERx"}`)}}},
		{Kind: fantasy.EventPartEnd, Index: 2, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "c", Name: "object", Input: jsontext.Value(aliceJSON)}}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishToolCalls},
	}
	_ = evs
	s := Stream[person](t.Context(), newFake(fantasytest.Turn{Events: evs}), Call{Request: template(), Mode: ModeTool})
	var names []string
	for p, err := range s.Partial() {
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, p.Name)
	}
	if !slices.Equal(names, []string{"", "Alice"}) {
		t.Errorf("names = %q", names)
	}
	if res, err := s.Result(); err != nil || res.Object != alice {
		t.Errorf("%+v %v", res, err)
	}
}

func TestStreamClose(t *testing.T) {
	s := Stream[profile](t.Context(), newFake(streamTurn(chunks(profileJSON, 4), "", fantasy.FinishStop)), Call{Request: template(), Mode: ModeNative})
	for range s.Partial() {
		break
	}
	s.Close()
	s.Close()
	res, err := s.Result()
	if res != nil || err == nil || !errors.Is(err, ErrNoObject) {
		t.Errorf("after Close: %+v, %v", res, err)
	}
	// Close before use sends nothing.
	f := newFake(textTurn(aliceJSON))
	s2 := Stream[person](t.Context(), f, Call{Request: template(), Mode: ModeNative})
	s2.Close()
	if len(f.Requests()) != 0 {
		t.Error("Close before use sent a request")
	}
}

func TestStreamContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := Stream[profile](ctx, newFake(streamTurn(chunks(profileJSON, 4), "", fantasy.FinishStop)), Call{Request: template(), Mode: ModeNative})
	for range s.Partial() {
		cancel()
	}
	res, err := s.Result()
	if res != nil || !errors.Is(err, context.Canceled) {
		t.Errorf("%+v, %v", res, err)
	}
}

// TestStreamResultMatchesGenerate: for any reply, Stream's Result and
// Generate agree, success or failure.
func TestStreamResultMatchesGenerate(t *testing.T) {
	for _, reply := range []string{aliceJSON, `{"name":"A"}`, "```\n" + aliceJSON + "\n```", "nope", `{"name":"A","age":1,"city":"P","x":1}`, `{"name":"A","age":1,"city":"P"} {`} {
		for _, mode := range []Mode{ModeNative, ModeText, ModeAuto} {
			c := Call{Request: template(), Mode: mode, Attempts: 2}
			g, gerr := Generate[person](t.Context(), newFake(textTurn(reply), textTurn(reply), textTurn(reply), textTurn(reply)), c)
			r, rerr := Stream[person](t.Context(), newFake(streamTurn(chunks(reply, 3), "", fantasy.FinishStop), streamTurn(chunks(reply, 3), "", fantasy.FinishStop), streamTurn(chunks(reply, 3), "", fantasy.FinishStop), streamTurn(chunks(reply, 3), "", fantasy.FinishStop)), c).Result()
			if (g == nil) != (r == nil) || (gerr == nil) != (rerr == nil) {
				t.Fatalf("%q %v: generate %v/%v, stream %v/%v", reply, mode, g, gerr, r, rerr)
			}
			if g != nil && (g.Object != r.Object || !bytes.Equal(g.Raw, r.Raw) || g.Attempts != r.Attempts) {
				t.Errorf("%q %v: %+v vs %+v", reply, mode, g, r)
			}
			if gerr != nil {
				ge, re := asError(t, gerr), asError(t, rerr)
				if ge.Cause.Error() != re.Cause.Error() || ge.Attempts != re.Attempts {
					t.Errorf("%q %v: %v vs %v", reply, mode, gerr, rerr)
				}
			}
		}
	}
}
