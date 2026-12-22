package object

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"iter"
	"reflect"
	"slices"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/fantasytest"
)

// learner replies with bad until the last message of the request mentions
// hint, then with good, as a model that reads its feedback would.
func learner(hint string, bad, good fantasytest.Turn, reqs *[]fantasy.Request) fantasy.Model {
	return fantasy.ModelFunc(func(ctx context.Context, req *fantasy.Request) iter.Seq2[fantasy.Event, error] {
		*reqs = append(*reqs, *req.Clone())
		last := req.Messages[len(req.Messages)-1]
		text := last.Text()
		for _, p := range last.Parts {
			if p.ToolResult != nil {
				text += fantasy.Message{Parts: p.ToolResult.Parts}.Text()
			}
		}
		turn := bad
		if strings.Contains(text, hint) {
			turn = good
		}
		return turn.Seq(ctx, "fake", req.Model, len(*reqs))
	})
}

// callTurn is a tool call with an ID, as every API client reports it.
func callTurn(calls ...fantasy.ToolCall) fantasytest.Turn {
	t := fantasytest.Turn{Usage: usage1}
	for _, c := range calls {
		t.Parts = append(t.Parts, fantasy.ToolCallPart(c))
	}
	return t
}

func TestRetryShowsTheModelItsError(t *testing.T) {
	noAge := `{"name":"Alice","city":"Paris"}`
	tooOld := errors.New("age must be below 40")
	validate := func(v jsontext.Value) error {
		if strings.Contains(string(v), `"age":99`) {
			return tooOld
		}
		return nil
	}
	call := func(input string) fantasytest.Turn {
		return callTurn(fantasy.ToolCall{ID: "c1", Name: "object", Input: jsontext.Value(input)})
	}
	for _, tc := range []struct {
		name, hint string
		mode       Mode
		bad, good  fantasytest.Turn
	}{
		{"schema, native", "missing required member(s) age", ModeNative, textTurn(noAge), textTurn(aliceJSON)},
		{"parse, native", errNotJSON.Error(), ModeNative, textTurn("Alice is 30"), textTurn(aliceJSON)},
		{"validate, text", tooOld.Error(), ModeText, textTurn(`{"name":"Alice","age":99,"city":"Paris"}`), textTurn(aliceJSON)},
		{"schema, tool", "missing required member(s) age", ModeTool, call(noAge), call(aliceJSON)},
		{"validate, tool", tooOld.Error(), ModeTool, call(`{"name":"Alice","age":99,"city":"Paris"}`), call(aliceJSON)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reqs []fantasy.Request
			c := Call{Request: template(), Mode: tc.mode, Retries: 1, Validate: validate}
			// Spare capacity: an append in place would write to it.
			c.Request.Messages = append(make([]fantasy.Message, 0, 8), c.Request.Messages...)
			before := slices.Clone(c.Request.Messages[:8])
			res, err := Generate[person](t.Context(), learner(tc.hint, tc.bad, tc.good, &reqs), c)
			if err != nil || res.Object != alice || res.Attempts != 2 || res.Usage != sum(2) {
				t.Fatalf("%+v, %v", res, err)
			}
			if !reflect.DeepEqual(c.Request.Messages[:8], before) {
				t.Error("the caller's messages changed")
			}
			msgs := reqs[1].Messages
			if len(msgs) != 3 || !reflect.DeepEqual(msgs[0], before[0]) || msgs[1].Role != fantasy.RoleAssistant || !reflect.DeepEqual(msgs[1].Parts, tc.bad.Parts) {
				t.Fatalf("messages %+v", msgs)
			}
			if tc.mode != ModeTool {
				if msgs[2].Role != fantasy.RoleUser {
					t.Errorf("feedback %+v", msgs[2])
				}
				return
			}
			if r := msgs[2].Parts[0].ToolResult; msgs[2].Role != fantasy.RoleTool || r == nil || !r.IsError || r.CallID != "c1" || r.Name != "object" {
				t.Errorf("feedback %+v", msgs[2])
			}
		})
	}
}

// Every tool call of a rejected reply is answered, in any mode: the APIs
// refuse a call without a result.
func TestRetryAnswersEveryCall(t *testing.T) {
	calls := []fantasy.ToolCall{
		{ID: "a", Name: "search", Input: jsontext.Value(`{}`)},
		{ID: "b", Name: "object", Input: jsontext.Value(`{"name":"A"}`)},
	}
	for _, mode := range []Mode{ModeTool, ModeNative} {
		good := textTurn(aliceJSON)
		if mode == ModeTool {
			good = toolTurn("object", aliceJSON)
		}
		var reqs []fantasy.Request
		if _, err := Generate[person](t.Context(), learner("Rejected", callTurn(calls...), good, &reqs), Call{Request: template(), Mode: mode, Retries: 1}); err != nil {
			t.Fatal(mode, err)
		}
		last := reqs[1].Messages[2]
		if last.Role != fantasy.RoleTool || len(last.Parts) != 2 || last.Parts[0].ToolResult.CallID != "a" || last.Parts[1].ToolResult.CallID != "b" {
			t.Errorf("%v: %+v", mode, last)
		}
	}
}

// A reply with no content is not replayed, only complained about.
func TestRetryAfterEmptyReply(t *testing.T) {
	for _, bad := range []fantasytest.Turn{
		textTurn(" \n"),
		{Parts: []fantasy.Part{{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: "hm"}}}, Usage: usage1},
	} {
		var reqs []fantasy.Request
		res, err := Generate[person](t.Context(), learner("the reply is empty", bad, textTurn(aliceJSON), &reqs), Call{Request: template(), Mode: ModeNative, Retries: 1})
		if err != nil || res.Object != alice {
			t.Fatal(err)
		}
		if msgs := reqs[1].Messages; len(msgs) != 2 || msgs[1].Role != fantasy.RoleUser {
			t.Errorf("messages %+v", msgs)
		}
	}
}

func TestGenerateValueRetryFeedback(t *testing.T) {
	var reqs []fantasy.Request
	c := Call{Request: template(), Mode: ModeNative, Retries: 1, Schema: jsontext.Value(`{"type":"object","required":["n"],"properties":{"n":{"type":"integer"}}}`)}
	res, err := GenerateValue(t.Context(), learner("missing required member(s) n", textTurn(`{}`), textTurn(`{"n":1}`), &reqs), c)
	if err != nil || string(res.Object) != `{"n":1}` {
		t.Fatalf("%+v, %v", res, err)
	}
}

type span struct {
	From int `json:"from"`
	To   int `json:"to"`
}

func (s *span) Validate() error {
	if s.From > s.To {
		return errors.New("from is after to")
	}
	return nil
}

type valueSpan struct {
	N int `json:"n"`
}

func (s valueSpan) Validate() error {
	if s.N == 0 {
		return errors.New("n is zero")
	}
	return nil
}

func TestTypeValidates(t *testing.T) {
	bad, good := textTurn(`{"from":2,"to":1}`), textTurn(`{"from":1,"to":2}`)
	c := Call{Request: template(), Mode: ModeText, Retries: 1}
	var reqs []fantasy.Request
	res, err := Generate[span](t.Context(), learner("from is after to", bad, good, &reqs), c)
	if err != nil || res.Object != (span{1, 2}) || res.Attempts != 2 {
		t.Fatalf("Generate: %+v, %v", res, err)
	}
	reqs = nil
	res, err = Stream[span](t.Context(), learner("from is after to", bad, good, &reqs), c).Result()
	if err != nil || res.Object != (span{1, 2}) || res.Attempts != 2 {
		t.Fatalf("Stream: %+v, %v", res, err)
	}

	// It is a check of content, so no repair is tried; it runs before
	// Call.Validate, which runs only on what it accepts.
	var seen []string
	c = Call{Request: template(), Mode: ModeNative, Retries: 1,
		Repair: func(context.Context, jsontext.Value, error) (jsontext.Value, bool) {
			t.Error("repaired a reply its type refused")
			return nil, false
		},
		Validate: func(v jsontext.Value) error { seen = append(seen, string(v)); return errors.New("still no") },
	}
	_, err = Generate[span](t.Context(), newFake(bad, good), c)
	if e := asError(t, err); !strings.Contains(e.Cause.Error(), "still no") || !slices.Equal(seen, []string{`{"from":1,"to":2}`}) {
		t.Errorf("%v, Call.Validate saw %q", err, seen)
	}

	// A method on the value counts too.
	_, err = Generate[valueSpan](t.Context(), newFake(textTurn(`{"n":0}`)), Call{Request: template(), Mode: ModeNative})
	if e := asError(t, err); !strings.Contains(e.Cause.Error(), "n is zero") {
		t.Error(err)
	}

	// A pointer type has its method on the value, not on *T.
	testPointerValidates[*span](t, "from is after to", `{"from":2,"to":1}`, `{"from":1,"to":2}`,
		`{"type":["object","null"],"properties":{"from":{"type":"integer"},"to":{"type":"integer"}}}`)
	testPointerValidates[*valueSpan](t, "n is zero", `{"n":0}`, `{"n":1}`,
		`{"type":["object","null"],"properties":{"n":{"type":"integer"}}}`)
}

// testPointerValidates checks a pointer T: its Validate refuses bad and
// takes good, and a null reply runs only Call.Validate.
func testPointerValidates[T interface {
	comparable
	Validate() error
}](t *testing.T, why, bad, good, nullable string) {
	t.Helper()
	var zero T
	c := Call{Request: template(), Mode: ModeNative, Retries: 1}
	var reqs []fantasy.Request
	res, err := Generate[T](t.Context(), learner(why, textTurn(bad), textTurn(good), &reqs), c)
	if err != nil || res.Object == zero || res.Object.Validate() != nil || res.Attempts != 2 {
		t.Fatalf("Generate[%T]: %+v, %v", zero, res, err)
	}
	reqs = nil
	res, err = Stream[T](t.Context(), learner(why, textTurn(bad), textTurn(good), &reqs), c).Result()
	if err != nil || res.Object == zero || res.Attempts != 2 {
		t.Fatalf("Stream[%T]: %+v, %v", zero, res, err)
	}
	_, err = Generate[T](t.Context(), newFake(textTurn(bad)), Call{Request: template(), Mode: ModeNative})
	if e := asError(t, err); !strings.Contains(e.Cause.Error(), why) {
		t.Errorf("%T: %v", zero, err)
	}

	// The derived schema refuses null outright.
	_, err = Generate[T](t.Context(), newFake(textTurn(`null`)), Call{Request: template(), Mode: ModeNative})
	if e := asError(t, err); !strings.Contains(e.Cause.Error(), "null") {
		t.Errorf("%T: %v", zero, err)
	}
	// One that allows it leaves a nil pointer, which has nothing to check.
	seen := 0
	res, err = Generate[T](t.Context(), newFake(textTurn(`null`)), Call{Request: template(), Mode: ModeNative, Schema: jsontext.Value(nullable),
		Validate: func(jsontext.Value) error { seen++; return nil }})
	if err != nil || res.Object != zero || seen != 1 {
		t.Errorf("%T: null: %+v, %v, Call.Validate ran %d times", zero, res, err, seen)
	}
}
