package object

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"reflect"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/fantasytest"
)

// markerOpt is an Option the template carries, to prove Call never edits
// the values a request shares with its clones.
type markerOpt struct{ N int }

func (*markerOpt) API() string { return "marker" }

func TestGenerateModes(t *testing.T) {
	tmpl := template()
	tmpl.Tools = []fantasy.ToolSpec{{Name: "lookup", Schema: jsontext.Value(`{"type":"object"}`)}}
	tmpl.System = []fantasy.Part{fantasy.TextPart("be brief")}
	tmpl.SetOption(&markerOpt{N: 1})

	for _, tc := range []struct {
		mode Mode
		turn fantasytest.Turn
		look func(t *testing.T, r fantasy.Request)
	}{
		{ModeNative, textTurn(aliceJSON), func(t *testing.T, r fantasy.Request) {
			if r.Output == nil || r.Output.Name != "person" || !strings.Contains(string(r.Output.Schema), `"city"`) {
				t.Errorf("Output = %+v", r.Output)
			}
			if len(r.Tools) != 1 || r.ToolChoice.Mode != fantasy.ToolAuto {
				t.Errorf("native mode touched tools: %v %v", r.Tools, r.ToolChoice)
			}
		}},
		{ModeTool, toolTurn("person", aliceJSON), func(t *testing.T, r fantasy.Request) {
			if r.Output != nil {
				t.Error("tool mode sent Output")
			}
			if len(r.Tools) != 2 || r.Tools[0].Name != "lookup" || r.Tools[1].Name != "person" || !strings.Contains(string(r.Tools[1].Schema), `"age"`) {
				t.Errorf("Tools = %+v", r.Tools)
			}
			if r.ToolChoice != (fantasy.ToolChoice{Mode: fantasy.ToolNamed, Name: "person"}) {
				t.Errorf("ToolChoice = %+v", r.ToolChoice)
			}
		}},
		{ModeText, textTurn(aliceJSON), func(t *testing.T, r fantasy.Request) {
			if r.Output != nil || len(r.Tools) != 1 {
				t.Error("text mode changed Output or Tools")
			}
			if len(r.System) != 2 || r.System[0].Text != "be brief" || !strings.Contains(r.System[1].Text, `"city"`) {
				t.Errorf("System = %+v", r.System)
			}
		}},
	} {
		t.Run(tc.mode.String(), func(t *testing.T) {
			before := tmpl.Clone()
			f := newFake(tc.turn)
			res, err := Generate[person](t.Context(), fantasytest.Check(t, "fake", f), Call{Request: tmpl, Name: "person", Mode: tc.mode})
			if err != nil {
				t.Fatal(err)
			}
			if res.Object != alice || string(res.Raw) != aliceJSON || res.Attempts != 1 || res.Usage != usage1 {
				t.Errorf("result = %+v", res)
			}
			if res.Finish == fantasy.FinishUnknown || res.Info.ID != "fake-1" {
				t.Errorf("Finish %v Info %+v come from the attempt", res.Finish, res.Info)
			}
			tc.look(t, f.Requests()[0])
			if !reflect.DeepEqual(tmpl, *before) {
				t.Errorf("template changed:\n%+v\n%+v", tmpl, *before)
			}
			if o, _ := fantasy.OptionFor[*markerOpt](&tmpl); o == nil || o.N != 1 {
				t.Error("the shared option was edited")
			}
			if o, _ := fantasy.OptionFor[*markerOpt](&f.Requests()[0]); o == nil {
				t.Error("options not passed on")
			}
		})
	}
}

func TestRawIsTheModelsBytes(t *testing.T) {
	// Out-of-order members, odd spacing and an escape a marshal would
	// change: Raw must keep all of it.
	reply := "\n  {\"city\" : \"Paris\",\n \"age\":30, \"name\":\"A\\u006cice\"}  \n"
	res, err := Generate[person](t.Context(), newFake(textTurn(reply)), Call{Request: template(), Mode: ModeNative})
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.TrimSpace(reply); string(res.Raw) != want {
		t.Errorf("Raw = %q, want %q", res.Raw, want)
	}
	if res.Object != alice {
		t.Errorf("Object = %+v", res.Object)
	}
}

func TestImagesRideInTheRequest(t *testing.T) {
	tmpl := template()
	img := fantasy.FilePart("image/png", []byte{0x89, 'P', 'N', 'G'})
	tmpl.Messages = []fantasy.Message{{Role: fantasy.RoleUser, Parts: []fantasy.Part{fantasy.TextPart("who?"), img}}}
	for _, mode := range []Mode{ModeNative, ModeTool, ModeText} {
		f := newFake(toolTurn("object", aliceJSON))
		if mode != ModeTool {
			f = newFake(textTurn(aliceJSON))
		}
		if _, err := Generate[person](t.Context(), f, Call{Request: tmpl, Mode: mode}); err != nil {
			t.Fatal(mode, err)
		}
		got := f.Requests()[0].Messages[0].Parts
		if len(got) != 2 || got[1].File == nil || string(got[1].File.Data) != "\x89PNG" || got[1].File.MediaType != "image/png" {
			t.Errorf("%v: image parts = %+v", mode, got)
		}
		if &got[1].File.Data[0] == &img.File.Data[0] {
			t.Errorf("%v: the template's image bytes are shared with the sent request", mode)
		}
	}
}

func TestMalformedReplies(t *testing.T) {
	for _, tc := range []struct {
		name  string
		mode  Mode
		turn  fantasytest.Turn
		call  func(*Call)
		want  string // a substring of the cause
		wantR string // Error.Raw
	}{
		{name: "fenced native", mode: ModeNative, turn: textTurn("```json\n" + aliceJSON + "\n```"), want: "not one valid JSON", wantR: "```json\n" + aliceJSON + "\n```"},
		{name: "truncated json", mode: ModeNative, turn: textTurn(`{"name":"Alice","age":3`), want: "not one valid JSON", wantR: `{"name":"Alice","age":3`},
		{name: "unknown member", mode: ModeNative, turn: textTurn(`{"name":"A","age":1,"city":"P","extra":true}`), want: `unknown member "extra"`},
		{name: "missing required", mode: ModeNative, turn: textTurn(`{"name":"A","age":1}`), want: "missing required member(s) city"},
		{name: "null required", mode: ModeNative, turn: textTurn(`{"name":null,"age":1,"city":"P"}`), want: "name must not be null"},
		{name: "wrong type", mode: ModeNative, turn: textTurn(`{"name":"A","age":"old","city":"P"}`), want: "age: expected integer, got string"},
		{name: "fraction for integer", mode: ModeNative, turn: textTurn(`{"name":"A","age":1.5,"city":"P"}`), want: "age: expected integer"},
		{name: "not an object", mode: ModeNative, turn: textTurn(`[{"a":1}]`), want: "the reply is array, the schema wants object"},
		{name: "null", mode: ModeNative, turn: textTurn(`null`), want: "the reply is null"},
		{name: "empty", mode: ModeNative, turn: textTurn(`  `), want: "the reply is empty"},
		{name: "prose only", mode: ModeText, turn: textTurn(`I cannot do that.`), want: "not one valid JSON"},
		{name: "tool not called", mode: ModeTool, turn: textTurn(`sorry`), want: `did not call the "object" tool`},
		{name: "other tool called", mode: ModeTool, turn: toolTurn("other", `{}`), want: `did not call the "object" tool`},
		{name: "text with repair disabled", mode: ModeText, turn: textTurn("```json\n" + aliceJSON + "\n```"), call: func(c *Call) { c.DisableRepair = true }, want: "not one valid JSON"},
		{name: "repair gives up", mode: ModeText, turn: textTurn(`Sure! {"name":"A","age":1,"city":"P"`), want: "not one valid JSON", wantR: `Sure! {"name":"A","age":1,"city":"P"`},
		{name: "repaired but still wrong", mode: ModeText, turn: textTurn("```json\n{\"name\":\"A\",}\n```"), want: "after repair: ", wantR: "```json\n{\"name\":\"A\",}\n```"},
		{name: "validate", mode: ModeNative, turn: textTurn(aliceJSON), call: func(c *Call) {
			c.Validate = func(v jsontext.Value) error { return errors.New("city must be Rome") }
		}, want: "validate: city must be Rome"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := Call{Request: template(), Mode: tc.mode}
			if tc.call != nil {
				tc.call(&c)
			}
			res, err := Generate[person](t.Context(), newFake(tc.turn), c)
			if res != nil {
				t.Fatalf("got a result %+v for a bad reply", res)
			}
			e := asError(t, err)
			if !errors.Is(err, ErrNoObject) || e.Cause == nil || !strings.Contains(e.Cause.Error(), tc.want) {
				t.Errorf("error = %v (cause %v), want cause containing %q", err, e.Cause, tc.want)
			}
			if tc.wantR != "" && string(e.Raw) != tc.wantR {
				t.Errorf("Raw = %q, want %q", e.Raw, tc.wantR)
			}
			if e.Usage != usage1 || e.Attempts != 1 || e.Finish != fantasy.FinishStop && e.Finish != fantasy.FinishToolCalls {
				t.Errorf("Usage %+v Attempts %d Finish %v", e.Usage, e.Attempts, e.Finish)
			}
		})
	}
}

func TestDefaultRepair(t *testing.T) {
	fenced := "Here you go:\n```json\n{\"name\":\"Alice\",'age':30,\"city\":\"Paris\",}\n```"
	for _, tc := range []struct {
		name string
		mode Mode
		turn fantasytest.Turn
		call func(*Call)
		ok   bool
		raw  string
	}{
		{"text", ModeText, textTurn(fenced), nil, true, `{"name":"Alice","age":30,"city":"Paris"}`},
		{"tool invalid args", ModeTool, rawToolTurn("object", `{"name":"Alice","age":30,"city":"Paris",}`), nil, true, `{"name":"Alice","age":30,"city":"Paris"}`},
		{"native has no default", ModeNative, textTurn(fenced), nil, false, ""},
		{"native explicit", ModeNative, textTurn(fenced), func(c *Call) { c.Repair = JSONRepair }, true, `{"name":"Alice","age":30,"city":"Paris"}`},
		{"custom", ModeNative, textTurn("{age=30}"), func(c *Call) {
			c.Repair = func(_ context.Context, raw jsontext.Value, err error) (jsontext.Value, bool) {
				if string(raw) != "{age=30}" || err == nil {
					t.Errorf("Repair got %q, %v", raw, err)
				}
				return jsontext.Value(aliceJSON), true
			}
		}, true, aliceJSON},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := Call{Request: template(), Mode: tc.mode}
			if tc.call != nil {
				tc.call(&c)
			}
			res, err := Generate[person](t.Context(), newFake(tc.turn), c)
			if (err == nil) != tc.ok {
				t.Fatalf("err = %v, want ok = %v", err, tc.ok)
			}
			if tc.ok && (res.Object != alice || string(res.Raw) != tc.raw) {
				t.Errorf("res = %+v raw %q", res.Object, res.Raw)
			}
		})
	}
}

func TestRepairNotCalledForGoodReplies(t *testing.T) {
	c := Call{Request: template(), Mode: ModeText, Repair: func(context.Context, jsontext.Value, error) (jsontext.Value, bool) {
		t.Error("Repair called for a valid reply")
		return nil, false
	}}
	if _, err := Generate[person](t.Context(), newFake(textTurn(aliceJSON)), c); err != nil {
		t.Fatal(err)
	}
}

func TestTruncatedIsNeverRepairedOrRetried(t *testing.T) {
	cut := fantasytest.Turn{Parts: []fantasy.Part{fantasy.TextPart(`{"name":"Alice","age":30,"ci`)}, Usage: usage1, Finish: fantasy.FinishLength}
	for _, mode := range []Mode{ModeNative, ModeText, ModeAuto} {
		f := newFake(cut, textTurn(aliceJSON))
		repaired := false
		_, err := Generate[person](t.Context(), f, Call{Request: template(), Mode: mode, Retries: 4,
			Repair: func(context.Context, jsontext.Value, error) (jsontext.Value, bool) {
				repaired = true
				return nil, false
			}})
		e := asError(t, err)
		if !errors.Is(err, ErrTruncated) || !errors.Is(err, ErrNoObject) || e.Finish != fantasy.FinishLength || e.Attempts != 1 || e.Usage != usage1 || repaired {
			t.Errorf("%v: %v attempts %d repaired %v", mode, err, e.Attempts, repaired)
		}
		if string(e.Raw) != `{"name":"Alice","age":30,"ci` || len(f.Requests()) != 1 {
			t.Errorf("%v: Raw %q, %d requests", mode, e.Raw, len(f.Requests()))
		}
	}
	// A tool call cut off keeps its raw input.
	f := newFake(fantasytest.Turn{Parts: []fantasy.Part{fantasy.ToolCallPart(fantasy.ToolCall{Name: "object", Input: jsontext.Value(`{"name":"Al`), Invalid: true})}, Finish: fantasy.FinishLength})
	_, err := Generate[person](t.Context(), f, Call{Request: template(), Mode: ModeTool, Retries: 2})
	if e := asError(t, err); !errors.Is(err, ErrTruncated) || string(e.Raw) != `{"name":"Al` {
		t.Errorf("tool: %v raw %q", err, e.Raw)
	}
}

func TestContentFilter(t *testing.T) {
	f := newFake(fantasytest.Turn{Parts: []fantasy.Part{fantasy.TextPart("")}, Finish: fantasy.FinishContentFilter, Usage: usage1})
	_, err := Generate[person](t.Context(), f, Call{Request: template(), Mode: ModeAuto, Retries: 2})
	if e := asError(t, err); e.Finish != fantasy.FinishContentFilter || e.Attempts != 1 || !strings.Contains(err.Error(), "content filter") || len(f.Requests()) != 1 {
		t.Errorf("%v (attempts %d, %d requests)", err, e.Attempts, len(f.Requests()))
	}
}

func TestRetries(t *testing.T) {
	bad := textTurn(`{"name":"A"}`)
	t.Run("succeeds on the third", func(t *testing.T) {
		f := newFake(bad, textTurn("nope {"), textTurn(aliceJSON))
		res, err := Generate[person](t.Context(), f, Call{Request: template(), Mode: ModeNative, Retries: 2})
		if err != nil {
			t.Fatal(err)
		}
		if res.Object != alice || res.Attempts != 3 || res.Usage != sum(3) {
			t.Errorf("res %+v attempts %d usage %+v", res.Object, res.Attempts, res.Usage)
		}
		rs := f.Requests()
		if len(rs) != 3 || len(rs[1].Messages) != 3 || len(rs[2].Messages) != 5 {
			t.Fatalf("%d requests, want 3 that grow by a reply and its error", len(rs))
		}
		for i := range rs {
			rs[i].Messages = rs[i].Messages[:1]
		}
		if !reflect.DeepEqual(rs[0], rs[1]) || !reflect.DeepEqual(rs[1], rs[2]) {
			t.Error("retries must change nothing but the messages")
		}
	})
	t.Run("exhausted", func(t *testing.T) {
		f := newFake(bad, bad, bad, textTurn(aliceJSON))
		_, err := Generate[person](t.Context(), f, Call{Request: template(), Mode: ModeNative, Retries: 2})
		e := asError(t, err)
		if e.Attempts != 3 || e.Usage != sum(3) || len(f.Requests()) != 3 || !strings.Contains(e.Cause.Error(), "missing required") {
			t.Errorf("attempts %d usage %+v requests %d cause %v", e.Attempts, e.Usage, len(f.Requests()), e.Cause)
		}
	})
	for _, n := range []int{0, -4} {
		f := newFake(bad, textTurn(aliceJSON))
		_, err := Generate[person](t.Context(), f, Call{Request: template(), Mode: ModeNative, Retries: n})
		if e := asError(t, err); e.Attempts != 1 || len(f.Requests()) != 1 {
			t.Errorf("Retries %d made %d calls", n, len(f.Requests()))
		}
	}
	t.Run("api error after a bad reply keeps the cost", func(t *testing.T) {
		f := newFake(bad, fantasytest.Turn{Err: &fantasy.Error{Kind: fantasy.ErrRateLimit, Message: "slow down"}})
		_, err := Generate[person](t.Context(), f, Call{Request: template(), Mode: ModeNative, Retries: 2})
		e := asError(t, err)
		var fe *fantasy.Error
		if !errors.As(err, &fe) || fe.Kind != fantasy.ErrRateLimit || fantasy.KindOf(err) != fantasy.ErrRateLimit {
			t.Errorf("the API error is not reachable: %v", err)
		}
		if e.Usage != usage1 || e.Attempts != 2 || !errors.Is(err, ErrNoObject) {
			t.Errorf("usage %+v attempts %d", e.Usage, e.Attempts)
		}
	})
	t.Run("validate retried", func(t *testing.T) {
		n := 0
		c := Call{Request: template(), Mode: ModeNative, Retries: 1, Validate: func(v jsontext.Value) error {
			if n++; n == 1 {
				return errors.New("try again")
			}
			return nil
		}}
		res, err := Generate[person](t.Context(), newFake(textTurn(aliceJSON), textTurn(aliceJSON)), c)
		if err != nil || res.Attempts != 2 {
			t.Fatalf("%v %+v", err, res)
		}
	})
}

func TestContextCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := Generate[person](ctx, newFake(textTurn(aliceJSON)), Call{Request: template(), Mode: ModeNative})
	asError(t, err)
	if !errors.Is(err, context.Canceled) || !errors.Is(err, ErrNoObject) {
		t.Errorf("err = %v", err)
	}
}

func TestAutoFallsBackWhenOutputIsIgnored(t *testing.T) {
	for _, tc := range []struct {
		name  string
		first fantasytest.Turn
	}{
		{"prose", textTurn("Sure, Alice is 30 and lives in Paris.")},
		{"empty", textTurn("")},
		{"whitespace", textTurn(" \n")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(tc.first, toolTurn("person", aliceJSON))
			res, err := Generate[person](t.Context(), f, Call{Request: template(), Name: "person", Mode: ModeAuto})
			if err != nil {
				t.Fatal(err)
			}
			rs := f.Requests()
			if res.Object != alice || res.Attempts != 2 || res.Usage != sum(2) || len(rs) != 2 {
				t.Fatalf("res %+v attempts %d usage %+v", res.Object, res.Attempts, res.Usage)
			}
			if rs[0].Output == nil || len(rs[0].Tools) != 0 {
				t.Error("first request is not native")
			}
			if rs[1].Output != nil || len(rs[1].Tools) != 1 || rs[1].ToolChoice.Name != "person" {
				t.Errorf("second request is not a forced tool call: %+v", rs[1])
			}
		})
	}
	t.Run("native works", func(t *testing.T) {
		f := newFake(textTurn(aliceJSON), toolTurn("person", aliceJSON))
		res, err := Generate[person](t.Context(), f, Call{Request: template(), Mode: ModeAuto})
		if err != nil || res.Attempts != 1 || len(f.Requests()) != 1 {
			t.Fatalf("%v %+v", err, res)
		}
	})
	t.Run("a malformed reply is not an ignored format", func(t *testing.T) {
		f := newFake(textTurn(`{"name":"A"}`), toolTurn("object", aliceJSON))
		_, err := Generate[person](t.Context(), f, Call{Request: template(), Mode: ModeAuto})
		if e := asError(t, err); e.Attempts != 1 || len(f.Requests()) != 1 {
			t.Errorf("fell back on a malformed reply: attempts %d", e.Attempts)
		}
	})
	t.Run("the fallback is not an attempt of the budget", func(t *testing.T) {
		f := newFake(textTurn("prose"), textTurn(""), toolTurn("object", `{"name":"A"}`), toolTurn("object", aliceJSON))
		// native: prose -> fallback to tool (free); tool reply 1 is a text turn with no
		// call (a failure, attempt 1 of 2), then a bad call (attempt 2): fail.
		_, err := Generate[person](t.Context(), f, Call{Request: template(), Mode: ModeAuto, Retries: 1})
		e := asError(t, err)
		if e.Attempts != 3 || e.Usage != sum(3) {
			t.Errorf("attempts %d usage %+v", e.Attempts, e.Usage)
		}
	})
	t.Run("fallback fails too", func(t *testing.T) {
		f := newFake(textTurn("prose"), textTurn("still prose"))
		_, err := Generate[person](t.Context(), f, Call{Request: template(), Mode: ModeAuto})
		if e := asError(t, err); e.Attempts != 2 || e.Usage != sum(2) || !strings.Contains(e.Cause.Error(), "did not call") {
			t.Errorf("%v", err)
		}
	})
}

// TestNeverZeroWithNilError throws odd replies at every mode: a result is
// a decoded, checked object, and nothing else is a nil error.
func TestNeverZeroWithNilError(t *testing.T) {
	replies := []string{"", " ", "{}", "[]", "null", "0", `"x"`, "{", "}", `{"name":"A"}`, aliceJSON, aliceJSON + aliceJSON, aliceJSON + " trailing", "x" + aliceJSON,
		`{"name":"A","age":1,"city":"P","name":"B"}`, "```\n" + aliceJSON + "\n```", `"{\"name\":\"A\"}"`, "\ufeff" + aliceJSON, `{"name":"A","age":1e400,"city":"P"}`}
	for _, mode := range []Mode{ModeAuto, ModeNative, ModeTool, ModeText} {
		for _, r := range replies {
			turns := []fantasytest.Turn{textTurn(r), toolTurn("object", r)}
			if !jsontext.Value(r).IsValid() {
				turns[1] = rawToolTurn("object", r)
			}
			for _, turn := range turns {
				res, err := Generate[person](t.Context(), newFake(turn, turn), Call{Request: template(), Mode: mode, Retries: 1})
				if (res == nil) == (err == nil) {
					t.Fatalf("mode %v reply %q: result %+v with error %v", mode, r, res, err)
				}
				if res != nil && (res.Raw == nil || !res.Raw.IsValid() || res.Object == (person{}) || res.Attempts == 0) {
					t.Errorf("mode %v reply %q: result %+v raw %q", mode, r, res.Object, res.Raw)
				}
			}
		}
	}
}

func TestInvalidCalls(t *testing.T) {
	_, err := Generate[chan int](t.Context(), newFake(), Call{Request: template()})
	var fe *fantasy.Error
	if !errors.As(err, &fe) || fe.Kind != fantasy.ErrInvalidRequest || fe.Param != "schema" {
		t.Errorf("unsupported T: %v", err)
	}
	_, err = GenerateValue(t.Context(), newFake(), Call{Request: template()})
	if !errors.As(err, &fe) || fe.Kind != fantasy.ErrInvalidRequest {
		t.Errorf("no schema: %v", err)
	}
	_, err = GenerateValue(t.Context(), newFake(), Call{Request: template(), Schema: jsontext.Value(`{"$ref":"#/x"}`)})
	if !errors.As(err, &fe) || fe.Kind != fantasy.ErrInvalidRequest {
		t.Errorf("bad schema: %v", err)
	}
}

// TestGenerateValueRuntimeSchema: a schema written at run time, with
// combinators, validates what reflection could not derive.
func TestGenerateValueRuntimeSchema(t *testing.T) {
	sch := jsontext.Value(`{"type":"object","additionalProperties":false,"required":["kind","items"],"properties":{
		"kind":{"type":"string","enum":["a","b"]},
		"items":{"type":"array","items":{"anyOf":[{"type":"integer"},{"type":"object","required":["id"],"properties":{"id":{"type":"string"}},"additionalProperties":false}]}},
		"note":{"type":["string","null"]}}}`)
	for _, tc := range []struct {
		reply, wantErr string
	}{
		{`{"kind":"a","items":[1,{"id":"x"},2],"note":null}`, ""},
		{`{"kind":"a","items":[]}`, ""},
		{`{"kind":"a","items":[1.5]}`, "expected integer"},
		{`{"kind":"a","items":["s"]}`, "expected integer or object, got string"},
		{`{"kind":"a","items":[{"id":3}]}`, "expected string"},
		{`{"kind":"a","items":[{}]}`, "missing required member(s) id"},
		{`{"kind":"a","items":[{"id":"x","y":1}]}`, `unknown member "y"`},
		{`{"kind":"a"}`, "missing required member(s) items"},
		{`{"kind":"a","items":[],"zzz":1}`, `unknown member "zzz"`},
		{`{"kind":"a","items":null}`, "items must not be null"},
	} {
		res, err := GenerateValue(t.Context(), newFake(textTurn(tc.reply)), Call{Request: template(), Schema: sch, Mode: ModeNative})
		switch {
		case tc.wantErr == "" && (err != nil || string(res.Raw) != tc.reply || string(res.Object) != tc.reply):
			t.Errorf("%s: %v %+v", tc.reply, err, res)
		case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
			t.Errorf("%s: err %v, want %q", tc.reply, err, tc.wantErr)
		}
	}
}
