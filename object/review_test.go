package object

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"iter"
	"math/big"
	"math/rand/v2"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/fantasytest"
	"charm.land/fantasy/v2/internal/jsonshape"
)

// Tests for the review of the first version: leaks, quadratic partials,
// fallback, roots, misuse, null, repair reporting and the minor items.

func invalidRequest(t *testing.T, err error, param, msg string) {
	t.Helper()
	var fe *fantasy.Error
	if !errors.As(err, &fe) || fe.Kind != fantasy.ErrInvalidRequest || (param != "" && fe.Param != param) || !strings.Contains(fe.Message, msg) {
		t.Errorf("err = %v, want ErrInvalidRequest (%s) containing %q", err, param, msg)
	}
}

// 1. An abandoned stream must not pin a goroutine and the model's response.
// The signal is the model's own: each response's deferred close reports
// on a channel, so the test waits for exactly that event (the GC runs on
// a ticker until it has come 100 times) and counts no goroutines.
func TestAbandonedStreamsAreReclaimed(t *testing.T) {
	const streams = 100
	var open atomic.Int32
	closed := make(chan struct{}, streams)
	m := fantasy.ModelFunc(func(ctx context.Context, req *fantasy.Request) iter.Seq2[fantasy.Event, error] {
		inner := newFake(streamTurn(chunks(profileJSON, 5), "", fantasy.FinishStop)).Stream(ctx, req)
		return func(yield func(fantasy.Event, error) bool) {
			open.Add(1)
			defer func() { // stands for closing the HTTP body
				open.Add(-1)
				closed <- struct{}{}
			}()
			for ev, err := range inner {
				if !yield(ev, err) {
					return
				}
			}
		}
	})
	for range streams {
		s := Stream[profile](t.Context(), m, Call{Request: template(), Mode: ModeNative})
		for range s.Partial() {
			break
		}
	}
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	// Only a bound on a hang: reclaiming takes a few GC cycles.
	deadline := time.NewTimer(time.Minute)
	defer deadline.Stop()
	for reclaimed := 0; reclaimed < streams; {
		select {
		case <-closed:
			reclaimed++
		case <-tick.C:
			runtime.GC()
		case <-deadline.C:
			t.Fatalf("%d of %d abandoned streams reclaimed, %d responses still open", reclaimed, streams, open.Load())
		}
	}
	if n := open.Load(); n != 0 {
		t.Errorf("%d responses still open", n)
	}
}

// 9. Close ends the call with a cause callers can match.
func TestCloseIsCanceled(t *testing.T) {
	s := Stream[profile](t.Context(), newFake(streamTurn(chunks(profileJSON, 4), "", fantasy.FinishStop)), Call{Request: template(), Mode: ModeNative})
	for range s.Partial() {
		break
	}
	s.Close()
	if _, err := s.Result(); !errors.Is(err, context.Canceled) || !errors.Is(err, ErrNoObject) {
		t.Errorf("after Close: %v", err)
	}
}

// 2. Partial decodes geometrically often, not on every change.
type bigList struct {
	Items []struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
	} `json:"items"`
}

func bigObject(n int) string {
	var b strings.Builder
	b.WriteString(`{"items":[`)
	for i := range n {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"id":%d,"name":"item number %d"}`, i, i)
	}
	b.WriteString(`]}`)
	return b.String()
}

func TestPartialCostIsBounded(t *testing.T) {
	const n = 8000
	deltas := chunks(bigObject(n), 64)
	s := Stream[bigList](t.Context(), newFake(streamTurn(deltas, "", fantasy.FinishStop)), Call{Request: template(), Mode: ModeNative})
	yields, prev, start := 0, -1, time.Now()
	var last bigList
	for p, err := range s.Partial() {
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Items) < prev {
			t.Fatalf("partial shrank: %d after %d items", len(p.Items), prev)
		}
		prev, last = len(p.Items), p
		yields++
	}
	if yields > 300 {
		t.Errorf("%d partials (decodes) for %d deltas: cost grows with every delta", yields, len(deltas))
	}
	if len(last.Items) != n {
		t.Errorf("the last partial holds %d of %d items: the end must always be decoded", len(last.Items), n)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %v", d)
	}
	if res, err := s.Result(); err != nil || len(res.Object.Items) != n {
		t.Errorf("Result: %v", err)
	}
}

func BenchmarkStreamPartialLarge(b *testing.B) {
	deltas := chunks(bigObject(8000), 64)
	b.ReportAllocs()
	for b.Loop() {
		s := Stream[bigList](b.Context(), newFake(streamTurn(deltas, "", fantasy.FinishStop)), Call{Request: template(), Mode: ModeNative})
		for _, err := range s.Partial() {
			if err != nil {
				b.Fatal(err)
			}
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*len(deltas)), "ns/delta")
}

// 3. ModeAuto falls back when the native reply is not exactly one JSON value.
func TestAutoFallsBackOnUnparsableNativeReply(t *testing.T) {
	for _, reply := range []string{"I can't use {format} here.", "```json\n" + aliceJSON + "\n```", `{"name":"Alice","age":3`, "Sure! " + aliceJSON} {
		f := newFake(textTurn(reply), toolTurn("object", aliceJSON))
		res, err := Generate[person](t.Context(), f, Call{Request: template(), Mode: ModeAuto})
		if err != nil || res.Object != alice || res.Attempts != 2 || res.Usage != sum(2) {
			t.Errorf("%q: %+v %v", reply, res, err)
			continue
		}
		if rs := f.Requests(); len(rs) != 2 || rs[0].Output == nil || len(rs[1].Tools) != 1 || rs[1].Output != nil {
			t.Errorf("%q: second request is not the tool fallback", reply)
		}
	}
	// A reply that parses but breaks the schema is a failed attempt, not an ignored format.
	f := newFake(textTurn(`{"name":"A"}`), toolTurn("object", aliceJSON))
	if _, err := Generate[person](t.Context(), f, Call{Request: template(), Mode: ModeAuto}); err == nil || len(f.Requests()) != 1 {
		t.Errorf("fell back on a schema failure: %v", err)
	}
	// Explicit native mode never falls back.
	f = newFake(textTurn("```json\n"+aliceJSON+"\n```"), toolTurn("object", aliceJSON))
	if _, err := Generate[person](t.Context(), f, Call{Request: template(), Mode: ModeNative}); err == nil || len(f.Requests()) != 1 {
		t.Errorf("native mode fell back: %v", err)
	}
}

// 4. Roots that are not objects.
func TestNonObjectRoots(t *testing.T) {
	ctx := t.Context()
	for _, mode := range []Mode{ModeNative, ModeText} {
		if r, err := Generate[string](ctx, newFake(textTurn(`"hello"`)), Call{Request: template(), Mode: mode}); err != nil || r.Object != "hello" || string(r.Raw) != `"hello"` {
			t.Errorf("%v string: %+v %v", mode, r, err)
		}
		if r, err := Generate[int](ctx, newFake(textTurn(" 42\n")), Call{Request: template(), Mode: mode}); err != nil || r.Object != 42 || string(r.Raw) != "42" {
			t.Errorf("%v int: %+v %v", mode, r, err)
		}
		if r, err := Generate[[]int](ctx, newFake(textTurn(`[1,2,3]`)), Call{Request: template(), Mode: mode}); err != nil || len(r.Object) != 3 {
			t.Errorf("%v []int: %+v %v", mode, r, err)
		}
		if _, err := Generate[[]int](ctx, newFake(textTurn(`[1,"x"]`)), Call{Request: template(), Mode: mode}); err == nil {
			t.Errorf("%v: accepted a string in []int", mode)
		}
	}
	f := newFake(toolTurn("object", `[1]`))
	for _, mode := range []Mode{ModeTool} {
		_, err := Generate[[]int](ctx, f, Call{Request: template(), Mode: mode})
		invalidRequest(t, err, "schema", "object")
		_, err = Generate[string](ctx, f, Call{Request: template(), Mode: mode})
		invalidRequest(t, err, "schema", "object")
	}
	if len(f.Requests()) != 0 {
		t.Error("a request was sent for a schema no tool API accepts")
	}
	// Auto asks natively and has no tool to fall back to.
	f = newFake(textTurn(`[4]`))
	if r, err := Generate[[]int](ctx, f, Call{Request: template(), Mode: ModeAuto}); err != nil || r.Object[0] != 4 {
		t.Errorf("auto []int: %v", err)
	}
	f = newFake(textTurn(`prose`), toolTurn("object", `{}`))
	if _, err := Generate[[]int](ctx, f, Call{Request: template(), Mode: ModeAuto}); err == nil || len(f.Requests()) != 1 {
		t.Errorf("auto with an array root fell back: %v", err)
	}
	// Runtime schemas too, and streaming.
	if r, err := GenerateValue(ctx, newFake(textTurn(`["a"]`)), Call{Request: template(), Mode: ModeNative, Schema: jsontext.Value(`{"type":"array","items":{"type":"string"}}`)}); err != nil || string(r.Object) != `["a"]` {
		t.Errorf("GenerateValue array: %v", err)
	}
	s := Stream[[]int](ctx, newFake(streamTurn(chunks(`[1,2,3]`, 1), "", fantasy.FinishStop)), Call{Request: template(), Mode: ModeNative})
	var got [][]int
	for p, err := range s.Partial() {
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, p)
	}
	if len(got) != 4 || len(got[0]) != 0 || len(got[3]) != 3 {
		t.Errorf("array partials = %v", got)
	}
	s2 := Stream[string](ctx, newFake(streamTurn(chunks(`"hello"`, 2), "", fantasy.FinishStop)), Call{Request: template(), Mode: ModeText})
	if r, err := s2.Result(); err != nil || r.Object != "hello" {
		t.Errorf("stream string: %v", err)
	}
}

// 5. Misuse is loud.
func TestMisuseIsLoud(t *testing.T) {
	ctx := t.Context()
	tool := fantasy.ToolSpec{Name: "object", Schema: jsontext.Value(`{"type":"object"}`)}
	for _, tc := range []struct {
		name string
		call func(*Call)
		want string
	}{
		{"mode out of range", func(c *Call) { c.Mode = 9 }, "Mode"},
		{"name with a space", func(c *Call) { c.Name = "my object" }, "Name"},
		{"name with a dot", func(c *Call) { c.Name = "a.b" }, "Name"},
		{"name too long", func(c *Call) { c.Name = strings.Repeat("a", 65) }, "Name"},
		{"duplicate tool", func(c *Call) { c.Mode = ModeTool; c.Request.Tools = []fantasy.ToolSpec{tool} }, "already has a tool named"},
		{"duplicate tool in auto", func(c *Call) { c.Request.Tools = []fantasy.ToolSpec{tool} }, "already has a tool named"},
		{"duplicate named", func(c *Call) {
			c.Name = "x1"
			c.Mode = ModeTool
			c.Request.Tools = []fantasy.ToolSpec{{Name: "x1", Schema: tool.Schema}}
		}, "already has a tool named"},
		{"tool choice none", func(c *Call) { c.Mode = ModeTool; c.Request.ToolChoice = fantasy.ToolChoice{Mode: fantasy.ToolNone} }, "ToolChoice"},
		{"tool choice in auto", func(c *Call) { c.Request.ToolChoice = fantasy.ToolChoice{Mode: fantasy.ToolRequired} }, "ToolChoice"},
	} {
		f := newFake(toolTurn("object", aliceJSON))
		c := Call{Request: template()}
		tc.call(&c)
		_, err := Generate[person](ctx, f, c)
		invalidRequest(t, err, "", tc.want)
		if len(f.Requests()) != 0 {
			t.Errorf("%s: sent a request", tc.name)
		}
		_, err = Stream[person](ctx, f, c).Result()
		invalidRequest(t, err, "", tc.want)
		_, err = GenerateValue(ctx, f, Call{Request: c.Request, Mode: c.Mode, Name: c.Name, Schema: jsontext.Value(`{"type":"object"}`)})
		invalidRequest(t, err, "", tc.want)
	}
	// Fine: a caller tool with another name, a choice in native and text mode, a legal name.
	other := fantasy.ToolSpec{Name: "lookup", Schema: tool.Schema}
	c := Call{Request: template(), Mode: ModeTool, Name: "Person_1-b"}
	c.Request.Tools = []fantasy.ToolSpec{other}
	if _, err := Generate[person](ctx, newFake(toolTurn("Person_1-b", aliceJSON)), c); err != nil {
		t.Error(err)
	}
	c = Call{Request: template(), Mode: ModeNative}
	c.Request.ToolChoice = fantasy.ToolChoice{Mode: fantasy.ToolNone}
	c.Request.Tools = []fantasy.ToolSpec{tool}
	if _, err := Generate[person](ctx, newFake(textTurn(aliceJSON)), c); err != nil {
		t.Errorf("native with the caller's own tools: %v", err)
	}
	// Attempts below one mean one.
	f := newFake(textTurn(`{}`), textTurn(aliceJSON))
	if _, err := Generate[person](ctx, f, Call{Request: template(), Mode: ModeNative, Retries: -3}); err == nil || len(f.Requests()) != 1 {
		t.Errorf("Attempts -3: %v", err)
	}
}

// 6. null where the schema does not constrain the type.
type anyBox struct {
	X any `json:"x"`
}

func TestNullWhereUnconstrained(t *testing.T) {
	ctx := t.Context()
	sch := jsontext.Value(`{"type":"object","additionalProperties":false,"required":["a","b","c","d"],"properties":{
		"a":{},"b":{"description":"anything"},"c":{"enum":["x",null]},"d":{"allOf":[{},{"description":"x"}]}}}`)
	reply := `{"a":null,"b":null,"c":null,"d":null}`
	if r, err := GenerateValue(ctx, newFake(textTurn(reply)), Call{Request: template(), Mode: ModeNative, Schema: sch}); err != nil || string(r.Raw) != reply {
		t.Errorf("GenerateValue: %v", err)
	}
	if r, err := Generate[anyBox](ctx, newFake(textTurn(`{"x":null}`)), Call{Request: template(), Mode: ModeNative}); err != nil || r.Object.X != nil {
		t.Errorf("anyBox: %v", err)
	}
	if r, err := Generate[map[string]any](ctx, newFake(textTurn(`{"k":null,"j":[null]}`)), Call{Request: template(), Mode: ModeNative}); err != nil || len(r.Object) != 2 {
		t.Errorf("map: %v", err)
	}
	// Still refused where a type says otherwise.
	typed := jsontext.Value(`{"type":"object","properties":{"s":{"type":"string"},"n":{"type":["integer","null"]}}}`)
	if _, err := GenerateValue(ctx, newFake(textTurn(`{"s":null}`)), Call{Request: template(), Mode: ModeNative, Schema: typed}); err == nil {
		t.Error("null accepted for a string")
	}
	if _, err := GenerateValue(ctx, newFake(textTurn(`{"n":null}`)), Call{Request: template(), Mode: ModeNative, Schema: typed}); err != nil {
		t.Error(err)
	}
	// A pointer field is listed as required but may be omitted or null; a
	// required string may not be omitted.
	type opt struct {
		N *int    `json:"n"`
		S *string `json:"s"`
	}
	for _, reply := range []string{`{}`, `{"n":null,"s":"x"}`, `{"n":3}`} {
		if _, err := Generate[opt](ctx, newFake(textTurn(reply)), Call{Request: template(), Mode: ModeNative}); err != nil {
			t.Errorf("%s: %v", reply, err)
		}
	}
	if _, err := Generate[opt](ctx, newFake(textTurn(`{"n":"x"}`)), Call{Request: template(), Mode: ModeNative}); err == nil {
		t.Error("a string accepted for *int")
	}
	type mixed struct {
		N    *int   `json:"n"`
		Name string `json:"name"`
	}
	if r, err := Generate[mixed](ctx, newFake(textTurn(`{"name":"a"}`)), Call{Request: template(), Mode: ModeNative}); err != nil || r.Object.N != nil || r.Object.Name != "a" {
		t.Errorf("omitted *int: %+v %v", r, err)
	}
	if _, err := Generate[mixed](ctx, newFake(textTurn(`{"n":1}`)), Call{Request: template(), Mode: ModeNative}); err == nil || !strings.Contains(err.Error(), "missing required member(s) name") {
		t.Errorf("omitted required string: %v", err)
	}
	if _, err := Generate[map[string]*int](ctx, newFake(textTurn(`{"a":null,"b":2}`)), Call{Request: template(), Mode: ModeNative}); err != nil {
		t.Errorf("null map value: %v", err)
	}
	if _, err := Generate[[]*int](ctx, newFake(textTurn(`[1,null]`)), Call{Request: template(), Mode: ModeNative}); err != nil {
		t.Errorf("null slice element: %v", err)
	}
}

// 7. Repair is reported, and runs only for parse and decode failures.
func TestRepairedAndRepairScope(t *testing.T) {
	ctx := t.Context()
	calls := 0
	count := func(context.Context, jsontext.Value, error) (jsontext.Value, bool) { calls++; return nil, false }
	for _, tc := range []struct {
		name  string
		reply string
		call  func(*Call)
		want  int
	}{
		{"missing required", `{"name":"A"}`, nil, 0},
		{"unknown member", `{"name":"A","age":1,"city":"C","zz":1}`, nil, 0},
		{"null", `{"name":null,"age":1,"city":"C"}`, nil, 0},
		{"wrong type", `{"name":"A","age":"x","city":"C"}`, nil, 0},
		{"validate", aliceJSON, func(c *Call) { c.Validate = func(jsontext.Value) error { return errors.New("no") } }, 0},
		{"parse", "```json\n" + aliceJSON + "\n```", nil, 1},
		{"decode", `{"name":"A","age":3e1,"city":"C"}`, nil, 1}, // an integral number in exponent form the int decoder refuses
		{"root kind", `"` + strings.ReplaceAll(aliceJSON, `"`, `\"`) + `"`, nil, 1},
	} {
		calls = 0
		c := Call{Request: template(), Mode: ModeNative, Repair: count}
		if tc.call != nil {
			tc.call(&c)
		}
		_, err := Generate[person](ctx, newFake(textTurn(tc.reply)), c)
		if err == nil || calls != tc.want {
			t.Errorf("%s: repair called %d times (want %d), err %v", tc.name, calls, tc.want, err)
		}
	}
	// Reported on success, and on a failure that repair did not cure.
	res, err := Generate[person](ctx, newFake(textTurn("```json\n"+aliceJSON+"\n```")), Call{Request: template(), Mode: ModeText})
	if err != nil || !res.Repaired || string(res.Raw) != aliceJSON {
		t.Errorf("repaired result: %+v %v", res, err)
	}
	res, err = Generate[person](ctx, newFake(textTurn(aliceJSON)), Call{Request: template(), Mode: ModeText})
	if err != nil || res.Repaired {
		t.Errorf("clean result marked repaired: %+v %v", res, err)
	}
	res, err = Generate[person](ctx, newFake(textTurn(`"{\"name\":\"Alice\",\"age\":30,\"city\":\"Paris\"}"`)), Call{Request: template(), Mode: ModeText})
	if err != nil || !res.Repaired || res.Object != alice {
		t.Errorf("double-encoded: %+v %v", res, err)
	}
	_, err = Generate[person](ctx, newFake(textTurn("```json\n{\"name\":\"A\"}\n```")), Call{Request: template(), Mode: ModeText})
	if e := asError(t, err); !e.Repaired {
		t.Errorf("failed after repair, Repaired = false: %v", err)
	}
	_, err = Generate[person](ctx, newFake(textTurn(`{"name":"A"}`)), Call{Request: template(), Mode: ModeText})
	if e := asError(t, err); e.Repaired {
		t.Errorf("not repaired, Repaired = true")
	}
	// The streamed result reports it too.
	sr, err := Stream[person](ctx, newFake(streamTurn(chunks("```json\n"+aliceJSON+"\n```", 4), "", fantasy.FinishStop)), Call{Request: template(), Mode: ModeText}).Result()
	if err != nil || !sr.Repaired {
		t.Errorf("stream: %+v %v", sr, err)
	}
}

// 10. A complete object cut off by the limit is still an object.
func TestCompleteObjectWithLengthFinish(t *testing.T) {
	turn := fantasytest.Turn{Parts: []fantasy.Part{fantasy.TextPart(aliceJSON)}, Usage: usage1, Finish: fantasy.FinishLength}
	res, err := Generate[person](t.Context(), newFake(turn), Call{Request: template(), Mode: ModeNative})
	if err != nil || res.Object != alice || res.Finish != fantasy.FinishLength || res.Attempts != 1 {
		t.Errorf("%+v %v", res, err)
	}
	// Not repaired to get there, and a Validate failure is its own cause.
	fenced := fantasytest.Turn{Parts: []fantasy.Part{fantasy.TextPart("```json\n" + aliceJSON + "\n```")}, Finish: fantasy.FinishLength}
	if _, err := Generate[person](t.Context(), newFake(fenced), Call{Request: template(), Mode: ModeText}); !errors.Is(err, ErrTruncated) {
		t.Errorf("repaired a truncated reply: %v", err)
	}
	f := newFake(turn, turn)
	_, err = Generate[person](t.Context(), f, Call{Request: template(), Mode: ModeNative, Retries: 2, Validate: func(jsontext.Value) error { return errors.New("no") }})
	if e := asError(t, err); errors.Is(err, ErrTruncated) || len(f.Requests()) != 1 || e.Finish != fantasy.FinishLength {
		t.Errorf("validate on a Length reply: %v (%d requests)", err, len(f.Requests()))
	}
	s, err := Stream[person](t.Context(), newFake(turn), Call{Request: template(), Mode: ModeNative}).Result()
	if err != nil || s.Finish != fantasy.FinishLength {
		t.Errorf("stream: %v", err)
	}
}

// 11.
func TestContentFilterSentinel(t *testing.T) {
	f := newFake(fantasytest.Turn{Parts: []fantasy.Part{fantasy.TextPart("")}, Finish: fantasy.FinishContentFilter})
	_, err := Generate[person](t.Context(), f, Call{Request: template()})
	if !errors.Is(err, fantasy.ErrContentFilter) || fantasy.KindOf(err) != fantasy.ErrContentFilter || !errors.Is(err, ErrNoObject) || errors.Is(err, ErrTruncated) {
		t.Errorf("%v", err)
	}
}

// 12. Integral numbers in any notation.
func TestIntegerNotations(t *testing.T) {
	sch := jsontext.Value(`{"type":"object","properties":{"n":{"type":"integer"}}}`)
	for n, ok := range map[string]bool{"1e20": true, "1E2": true, "10": true, "5.0": true, "0.0": true, "-0": true, "25e-1": false, "20e-1": true, "1.5": false, "0.5": false, "1e-1": false, "12345678901234567890123": true, "1e400": true, "0.00e5": true, "1.0000001e3": false} {
		_, err := GenerateValue(t.Context(), newFake(textTurn(`{"n":`+n+`}`)), Call{Request: template(), Mode: ModeNative, Schema: sch})
		if (err == nil) != ok {
			t.Errorf("%s: accepted = %v, want %v (%v)", n, err == nil, ok, err)
		}
	}
	r := rand.New(rand.NewPCG(1, 2))
	for range 20000 {
		var b strings.Builder
		if r.IntN(3) == 0 {
			b.WriteByte('-')
		}
		b.WriteString([]string{"0", "7", "10", "120", "3405"}[r.IntN(5)])
		if r.IntN(2) == 0 {
			b.WriteString("." + strings.Repeat("0", r.IntN(3)) + []string{"", "5", "25", "0", "001"}[r.IntN(5)])
		}
		if r.IntN(2) == 0 {
			fmt.Fprintf(&b, "%s%d", []string{"e", "E+", "e-"}[r.IntN(3)], r.IntN(6))
		}
		tok := b.String()
		rat, ok := new(big.Rat).SetString(tok)
		if !ok {
			t.Fatal(tok)
		}
		if got := jsonshape.ValidIntegral([]byte(tok)); got != rat.IsInt() {
			t.Fatalf("validIntegral(%s) = %v, exact value is integral: %v", tok, got, rat.IsInt())
		}
	}
}

// 13. Partial applies Result's acceptance rule to prose around the object.
func TestPartialAppliesResultsRule(t *testing.T) {
	ctx := t.Context()
	wrapped := "Sure! " + profileJSON
	run := func(mode Mode, reply string, configure func(*Call)) (objects, errs int, resErr error) {
		c := Call{Request: template(), Mode: mode}
		if configure != nil {
			configure(&c)
		}
		s := Stream[profile](ctx, newFake(streamTurn(chunks(reply, 7), "", fantasy.FinishStop)), c)
		for _, err := range s.Partial() {
			if err != nil {
				errs++
			} else {
				objects++
			}
		}
		_, resErr = s.Result()
		return
	}
	if o, e, err := run(ModeNative, wrapped, nil); o != 0 || e != 1 || err == nil {
		t.Errorf("native, prose before: %d objects, %d errors, Result %v", o, e, err)
	}
	if o, e, err := run(ModeNative, wrapped, func(c *Call) { c.DisableRepair = true }); o != 0 || e != 1 || err == nil {
		t.Errorf("native, repair disabled: %d objects, %d errors, Result %v", o, e, err)
	}
	if o, e, err := run(ModeNative, profileJSON+" thanks!", nil); e != 1 || err == nil || o == 0 {
		t.Errorf("native, prose after: %d objects, %d errors, Result %v", o, e, err)
	}
	if o, e, err := run(ModeText, wrapped, nil); o == 0 || e != 0 || err != nil {
		t.Errorf("text: %d objects, %d errors, Result %v", o, e, err)
	}
	if o, e, err := run(ModeNative, wrapped, func(c *Call) { c.Repair = JSONRepair }); o == 0 || e != 0 || err != nil {
		t.Errorf("native with JSONRepair: %d objects, %d errors, Result %v", o, e, err)
	}
	if o, e, err := run(ModeNative, profileJSON, nil); o == 0 || e != 0 || err != nil {
		t.Errorf("native, clean: %d objects, %d errors, Result %v", o, e, err)
	}
}

// A number is valid before it is complete; a cut-off root number is not
// an answer, while a closed string, array or object is.
func TestLengthWithRootNumber(t *testing.T) {
	cut := func(s string) fantasytest.Turn {
		return fantasytest.Turn{Parts: []fantasy.Part{fantasy.TextPart(s)}, Usage: usage1, Finish: fantasy.FinishLength}
	}
	ctx := t.Context()
	f := newFake(cut("12"), textTurn("123"))
	_, err := Generate[int](ctx, f, Call{Request: template(), Mode: ModeNative, Retries: 2})
	if e := asError(t, err); !errors.Is(err, ErrTruncated) || e.Attempts != 1 || string(e.Raw) != "12" || len(f.Requests()) != 1 {
		t.Errorf("number: %v", err)
	}
	if _, err := Generate[float64](ctx, newFake(cut("1.5")), Call{Request: template(), Mode: ModeNative}); !errors.Is(err, ErrTruncated) {
		t.Errorf("float: %v", err)
	}
	if r, err := Generate[int](ctx, newFake(textTurn("12")), Call{Request: template(), Mode: ModeNative}); err != nil || r.Object != 12 {
		t.Errorf("a number that finished normally: %v", err)
	}
	if r, err := Generate[string](ctx, newFake(cut(`"ab"`)), Call{Request: template(), Mode: ModeNative}); err != nil || r.Object != "ab" || r.Finish != fantasy.FinishLength {
		t.Errorf("string: %v", err)
	}
	if r, err := Generate[[]int](ctx, newFake(cut(`[1,2]`)), Call{Request: template(), Mode: ModeNative}); err != nil || len(r.Object) != 2 {
		t.Errorf("array: %v", err)
	}
	if r, err := Generate[bool](ctx, newFake(cut(`true`)), Call{Request: template(), Mode: ModeNative}); err != nil || !r.Object {
		t.Errorf("bool: %v", err)
	}
	if _, err := Stream[int](ctx, newFake(cut("12")), Call{Request: template(), Mode: ModeNative}).Result(); !errors.Is(err, ErrTruncated) {
		t.Errorf("stream: %v", err)
	}
}

func TestToolModeErrorNamesTheType(t *testing.T) {
	_, err := GenerateValue(t.Context(), newFake(), Call{Request: template(), Mode: ModeTool, Schema: jsontext.Value(`{"properties":{"a":{"type":"string"}}}`)})
	invalidRequest(t, err, "schema", "root has no type")
	_, err = GenerateValue(t.Context(), newFake(), Call{Request: template(), Mode: ModeTool, Schema: jsontext.Value(`{"type":"array"}`)})
	invalidRequest(t, err, "schema", "root is array")
}
