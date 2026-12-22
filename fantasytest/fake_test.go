package fantasytest

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
)

// tb records failures instead of reporting them, so tests can assert
// that a check fails. Cleanups run when the caller calls done.
type tb struct {
	testing.TB
	errs     []string
	logs     []string
	cleanups []func()
	skipped  bool
}

func (t *tb) Helper()                      {}
func (t *tb) Errorf(f string, args ...any) { t.errs = append(t.errs, fmt.Sprintf(f, args...)) }
func (t *tb) Fatalf(f string, args ...any) { t.Errorf(f, args...); panic(t) }
func (t *tb) Skipf(f string, args ...any)  { t.skipped = true; panic(t) }
func (t *tb) Cleanup(f func())             { t.cleanups = append(t.cleanups, f) }
func (t *tb) Logf(f string, args ...any)   { t.logs = append(t.logs, fmt.Sprintf(f, args...)) }
func (t *tb) logged(sub string) bool {
	return slices.ContainsFunc(t.logs, func(l string) bool { return strings.Contains(l, sub) })
}
func (t *tb) Failed() bool  { return len(t.errs) > 0 }
func (t *tb) Skipped() bool { return t.skipped }
func (t *tb) failed(sub string) bool {
	return slices.ContainsFunc(t.errs, func(e string) bool { return strings.Contains(e, sub) })
}
func (t *tb) done() {
	for _, f := range slices.Backward(t.cleanups) {
		f()
	}
}
func (t *tb) run(f func()) {
	defer func() {
		if r := recover(); r != nil && r != t {
			panic(r)
		}
	}()
	f()
}

// events turns a list of events into a stream that ends after them.
func events(evs ...fantasy.Event) iter.Seq2[fantasy.Event, error] {
	return func(yield func(fantasy.Event, error) bool) {
		for _, ev := range evs {
			if !yield(ev, nil) {
				return
			}
		}
	}
}

func drain(stream iter.Seq2[fantasy.Event, error]) (evs []fantasy.Event, err error) {
	for ev, e := range stream {
		if e != nil {
			return evs, e
		}
		evs = append(evs, ev)
	}
	return evs, nil
}

func TestFakeFollowsContract(t *testing.T) {
	call := fantasy.ToolCall{ID: "c1", Name: "add", Input: jsontext.Value(`{"a":1,"b":2}`)}
	f := &Fake{Turns: []Turn{
		{Parts: []fantasy.Part{fantasy.TextPart("héllo wörld")}, Usage: fantasy.Usage{InputTokens: 3, OutputTokens: 2}},
		{Parts: []fantasy.Part{
			{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Text: "think", Signature: []byte("sig")}},
			fantasy.TextPart("calling"),
			fantasy.ToolCallPart(call),
			fantasy.ToolCallPart(fantasy.ToolCall{Name: "noop"}),
			{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Type: "web_search_tool_result", Data: jsontext.Value(`{}`)}},
		}},
		{Parts: []fantasy.Part{fantasy.ToolCallPart(fantasy.ToolCall{ID: "c3", Name: "note", Input: jsontext.Value(`{"text":"1,2,`), Invalid: true})}, Finish: fantasy.FinishLength},
		{Parts: []fantasy.Part{fantasy.TextPart("partial")}, Err: errors.New("connection reset")},
		{Err: &fantasy.Error{Kind: fantasy.ErrAuth, Status: 401, Message: "bad key"}},
	}}
	m := Check(t, "fake", f)
	req := &fantasy.Request{Model: "m1", Messages: []fantasy.Message{fantasy.User("hi")}}

	r, err := fantasy.Generate(t.Context(), m, req)
	if err != nil || r.Text() != "héllo wörld" || r.Finish != fantasy.FinishStop || r.Usage.OutputTokens != 2 || r.Info.Model != "m1" {
		t.Fatalf("turn 1: %+v %v", r, err)
	}
	r, err = fantasy.Generate(t.Context(), m, req)
	if err != nil || r.Finish != fantasy.FinishToolCalls || len(r.Message.Parts) != 5 {
		t.Fatalf("turn 2: %+v %v", r, err)
	}
	if p := r.Message.Parts[0].Reasoning; p.Producer != "fake:m1" || string(p.Signature) != "sig" {
		t.Errorf("reasoning %+v", p)
	}
	if calls := r.Message.ToolCalls(); string(calls[0].Input) != string(call.Input) || string(calls[1].Input) != "{}" || calls[1].ID != "call-2-4" {
		t.Errorf("calls %+v", calls)
	}
	if f.Turns[1].Parts[0].Reasoning.Producer != "" {
		t.Error("Stream changed the script")
	}
	r, err = fantasy.Generate(t.Context(), m, req)
	if c := r.Message.ToolCalls(); err != nil || !c[0].Invalid || string(c[0].Input) != `"{\"text\":\"1,2,"` || r.Finish != fantasy.FinishLength {
		t.Fatalf("turn 3: %+v %v", r, err)
	}
	r, err = fantasy.Generate(t.Context(), m, req)
	if fantasy.KindOf(err) != fantasy.ErrTransient || r.Text() != "partial" {
		t.Fatalf("turn 4: %+v %v", r, err)
	}
	evs, err := drain(m.Stream(t.Context(), req))
	if fantasy.KindOf(err) != fantasy.ErrAuth || len(evs) != 0 {
		t.Fatalf("turn 5: %v %v", evs, err)
	}
	if _, err := drain(m.Stream(t.Context(), req)); err == nil || !strings.Contains(err.Error(), "5 turns and no Reply, got call 6") {
		t.Errorf("past the script: %v", err)
	}
	if got := f.Requests(); len(got) != 6 || got[0].Model != "m1" {
		t.Errorf("requests %+v", got)
	}
}

func TestFakeDeltas(t *testing.T) {
	f := &Fake{Turns: []Turn{{Parts: []fantasy.Part{fantasy.TextPart("abcd")}}}}
	evs, _ := drain(f.Stream(t.Context(), &fantasy.Request{}))
	var deltas []string
	for _, ev := range evs {
		if ev.Kind == fantasy.EventTextDelta {
			deltas = append(deltas, ev.Delta)
		}
	}
	if !slices.Equal(deltas, []string{"ab", "cd"}) || evs[0].Info.Model != "fake" {
		t.Errorf("deltas %q info %+v", deltas, evs[0].Info)
	}
}

func TestFakeCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	f := &Fake{Turns: []Turn{{Parts: []fantasy.Part{fantasy.TextPart("x")}}}}
	evs, err := drain(Check(t, "fake", f).Stream(ctx, &fantasy.Request{}))
	if len(evs) != 0 || fantasy.KindOf(err) != fantasy.ErrCanceled || !errors.Is(err, context.Canceled) {
		t.Errorf("%v %v", evs, err)
	}
}

func TestFakeRawEvents(t *testing.T) {
	raw := []fantasy.Event{{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "r", Model: "m", Header: http.Header{}}}}
	f := &Fake{Turns: []Turn{{Events: raw}}}
	rec := &tb{TB: t}
	evs, err := drain(CheckStream(rec, "fake", "m", f.Stream(t.Context(), &fantasy.Request{Model: "m"})))
	if len(evs) != 1 || err != nil || !rec.failed("without EventFinish") {
		t.Errorf("events %v err %v failures %q", evs, err, rec.errs)
	}
}

func TestCheckStreamCatches(t *testing.T) {
	start := fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "r", Model: "m", Header: http.Header{}}}
	text := func(i int, s string) []fantasy.Event {
		p := fantasy.TextPart(s)
		return []fantasy.Event{
			{Kind: fantasy.EventPartStart, Index: i, Part: &fantasy.Part{Kind: fantasy.PartText}},
			{Kind: fantasy.EventTextDelta, Index: i, Delta: s},
			{Kind: fantasy.EventPartEnd, Index: i, Part: &p},
		}
	}
	finish := fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop}
	bad := fantasy.TextPart("other")
	badCall := fantasy.ToolCallPart(fantasy.ToolCall{ID: "c", Name: "n", Input: jsontext.Value(`{}`), Invalid: true})
	reasoning := fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Producer: "other:m"}}
	cat := func(parts ...any) []fantasy.Event {
		var out []fantasy.Event
		for _, p := range parts {
			switch p := p.(type) {
			case fantasy.Event:
				out = append(out, p)
			case []fantasy.Event:
				out = append(out, p...)
			}
		}
		return out
	}
	for want, evs := range map[string][]fantasy.Event{
		"not EventStart":           cat(text(0, "a"), finish),
		"want dense index 0":       cat(start, text(1, "a"), finish),
		"deltas say":               cat(start, text(0, "a")[:2], fantasy.Event{Kind: fantasy.EventPartEnd, Index: 0, Part: &bad}, finish),
		"still open":               cat(start, text(0, "a")[:2], finish),
		"after the stream ended":   cat(start, finish, finish),
		"second EventStart":        cat(start, start, finish),
		"without EventFinish":      cat(start, text(0, "a")),
		"not a JSON string":        cat(start, fantasy.Event{Kind: fantasy.EventPartStart, Part: &fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "c", Name: "n"}}}, fantasy.Event{Kind: fantasy.EventPartEnd, Part: &badCall}, finish),
		"reasoning producer":       cat(start, fantasy.Event{Kind: fantasy.EventPartStart, Part: &fantasy.Part{Kind: fantasy.PartReasoning}}, fantasy.Event{Kind: fantasy.EventPartEnd, Part: &reasoning}, finish),
		"that is not an open text": cat(start, fantasy.Event{Kind: fantasy.EventTextDelta, Index: 0, Delta: "x"}, finish),
		"Keepalive carrying data":  cat(start, fantasy.Event{Kind: fantasy.EventKeepalive, Index: 3}, finish),
		"item 3 after the stream":  cat(start, finish, fantasy.Event{Kind: fantasy.EventKeepalive}),
	} {
		rec := &tb{TB: t}
		stream := func(yield func(fantasy.Event, error) bool) {
			for _, ev := range evs {
				if !yield(ev, nil) {
					return
				}
			}
		}
		drain(CheckStream(rec, "fake", "m", stream))
		if !rec.failed(want) {
			t.Errorf("%s: got failures %q", want, rec.errs)
		}
	}

	// The checks TestCheckStreamCatches' table has no room for: a part
	// that is incomplete at its end, or not the one it started as, and
	// a start that carries what belongs on the end.
	info := &fantasy.ResponseInfo{Model: "m"}
	startEv := fantasy.Event{Kind: fantasy.EventStart, Info: info}
	fin := fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop}
	part := func(i int, start, end fantasy.Part, deltas ...string) []fantasy.Event {
		evs := []fantasy.Event{{Kind: fantasy.EventPartStart, Index: i, Part: &start}}
		for _, d := range deltas {
			evs = append(evs, fantasy.Event{Kind: fantasy.EventToolInputDelta, Index: i, Delta: d})
		}
		return append(evs, fantasy.Event{Kind: fantasy.EventPartEnd, Index: i, Part: &end})
	}
	kind := func(k fantasy.PartKind) fantasy.Part { return fantasy.Part{Kind: k} }
	callStart := func(id, name string) fantasy.Part {
		return fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: id, Name: name}}
	}
	// quoted is raw as an Invalid tool call holds it: a JSON string.
	quoted := func(raw string) jsontext.Value { return jsontext.Value(strconv.Quote(raw)) }
	for want, mid := range map[string][]fantasy.Event{
		"EventStart without Info":                          {{Kind: fantasy.EventStart}},
		"unknown part kind 99":                             part(0, kind(99), kind(99)),
		"file part 0 without File":                         part(0, kind(fantasy.PartFile), kind(fantasy.PartFile)),
		"tool result part 0 without ToolResult":            part(0, kind(fantasy.PartToolResult), kind(fantasy.PartToolResult)),
		"carries annotations; they belong on EventPartEnd": {{Kind: fantasy.EventPartStart, Part: &fantasy.Part{Kind: fantasy.PartText, Annotations: []fantasy.Annotation{{Type: "url_citation", Raw: jsontext.Value(`{}`)}}}}},
		"ends as \"c2\" \"n\", but started as \"c\" \"n\"": part(0, callStart("c", "n"), fantasy.ToolCallPart(fantasy.ToolCall{ID: "c2", Name: "n", Input: jsontext.Value(`{}`)})),
		"started as \"c\" \"n\"":                           part(0, fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: "c", Name: "n"}}, fantasy.ToolCallPart(fantasy.ToolCall{ID: "c", Name: "n2", Input: jsontext.Value(`{}`)})),
		"differs from its deltas": part(0, callStart("c", "n"),
			fantasy.ToolCallPart(fantasy.ToolCall{ID: "c", Name: "n", Input: quoted(`{"a":1,`), Invalid: true}), `{"a":1`),
	} {
		rec := &tb{TB: t}
		drain(CheckStream(rec, "fake", "m", events(cat(startEv, mid, fin)...)))
		if !rec.failed(want) {
			t.Errorf("%s: got failures %q", want, rec.errs)
		}
	}
	// An invalid call's quoted input matches its deltas: valid.
	{
		rec := &tb{TB: t}
		drain(CheckStream(rec, "fake", "m", events(cat(startEv, part(0, callStart("c", "n"),
			fantasy.ToolCallPart(fantasy.ToolCall{ID: "c", Name: "n", Input: quoted(`{"a":1,`), Invalid: true}), `{"a":1,`), fin)...)))
		if len(rec.errs) > 0 {
			t.Errorf("a matching invalid call: %q", rec.errs)
		}
	}
	// However many items follow the end, it is reported once.
	rec := &tb{TB: t}
	drain(CheckStream(rec, "fake", "m", events(startEv, fin, fin, fin, fin)))
	if n := len(rec.errs); n != 1 || !rec.failed("after the stream ended") {
		t.Errorf("trailing items: %d failures %q, want one", n, rec.errs)
	}
	rec = &tb{TB: t}
	drain(CheckStream(rec, "fake", "m", events(startEv, fin)))
	if len(rec.errs) > 0 {
		t.Errorf("a well-formed stream: %q", rec.errs)
	}

	// FinishUnknown is a finish; the zero FinishReason is a missing one.
	rec = &tb{TB: t}
	drain(CheckStream(rec, "fake", "m", events(startEv, fantasy.Event{Kind: fantasy.EventFinish, Finish: fantasy.FinishUnknown})))
	if len(rec.errs) > 0 {
		t.Errorf("FinishUnknown: %q", rec.errs)
	}
	rec = &tb{TB: t}
	drain(CheckStream(rec, "fake", "m", events(startEv, fantasy.Event{Kind: fantasy.EventFinish})))
	if !rec.failed("EventFinish without a Finish") {
		t.Errorf("finish without a reason: %q", rec.errs)
	}

	rec = &tb{TB: t}
	drain(CheckStream(rec, "fake", "m", func(yield func(fantasy.Event, error) bool) { yield(fantasy.Event{}, errors.New("plain")) }))
	if !rec.failed("not *fantasy.Error") {
		t.Errorf("plain error: %q", rec.errs)
	}

	// Keepalives may come anywhere before the end, even first.
	ka := fantasy.Event{Kind: fantasy.EventKeepalive}
	for name, evs := range map[string][]fantasy.Event{
		"around parts": cat(ka, start, ka, text(0, "a")[0], ka, text(0, "a")[1:], ka, finish),
		"before error": {ka},
	} {
		rec = &tb{TB: t}
		drain(CheckStream(rec, "fake", "m", func(yield func(fantasy.Event, error) bool) {
			for _, ev := range evs {
				if !yield(ev, nil) {
					return
				}
			}
			if name == "before error" {
				yield(fantasy.Event{}, &fantasy.Error{Kind: fantasy.ErrOverloaded})
			}
		}))
		if len(rec.errs) > 0 {
			t.Errorf("keepalive %s: %q", name, rec.errs)
		}
	}

	// Stopping early is the consumer's choice, not a broken stream.
	rec = &tb{TB: t}
	for range CheckStream(rec, "fake", "m", (&Fake{Turns: []Turn{{Parts: []fantasy.Part{fantasy.TextPart("ab")}}}}).Stream(t.Context(), &fantasy.Request{Model: "m"})) {
		break
	}
	if len(rec.errs) > 0 {
		t.Errorf("early stop: %q", rec.errs)
	}
}

func TestFakeReply(t *testing.T) {
	f := &Fake{
		Turns: []Turn{{Parts: []fantasy.Part{fantasy.TextPart("scripted")}}},
		Reply: func(_ context.Context, n int, req *fantasy.Request) Turn {
			return Turn{Parts: []fantasy.Part{fantasy.TextPart(fmt.Sprintf("reply %d to %s", n, req.Messages[0].Text()))}}
		},
	}
	m := Check(t, "fake", f)
	req := &fantasy.Request{Messages: []fantasy.Message{fantasy.User("hi")}}
	for _, want := range []string{"scripted", "reply 1 to hi", "reply 2 to hi"} {
		if got, err := fantasy.Text(t.Context(), m, req); err != nil || got != want {
			t.Errorf("got %q %v, want %q", got, err, want)
		}
	}
	_, err := fantasy.Text(t.Context(), &Fake{}, req)
	if fantasy.KindOf(err) != fantasy.ErrInvalidRequest {
		t.Errorf("unscripted call: %v", err)
	}
}

// Producers follow Reasoning.From: an app's "#tag" is allowed, and a
// request without a model is checked against the model EventStart names.
func TestCheckProducers(t *testing.T) {
	start := func(model string) fantasy.Event {
		return fantasy.Event{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{Model: model}}
	}
	reasoning := func(producer string) []fantasy.Event {
		p := fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: &fantasy.Reasoning{Producer: producer}}
		return []fantasy.Event{
			{Kind: fantasy.EventPartStart, Part: &fantasy.Part{Kind: fantasy.PartReasoning}},
			{Kind: fantasy.EventPartEnd, Part: &p},
			{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
		}
	}
	for _, c := range []struct {
		model, served, producer string
		ok                      bool
	}{
		{"m", "", "chat:m", true},
		{"m", "", "chat:m#key1", true},
		{"m", "", "chat/anthropic:m", true},
		{"", "qwen", "chat:qwen", true},
		{"m", "served", "chat:served", false},
		{"m", "", "other:m", false},
		{"m", "", "chat:m2", false},
		{"m", "", "chat/:m", false},
	} {
		rec := &tb{TB: t}
		evs := append([]fantasy.Event{start(c.served)}, reasoning(c.producer)...)
		drain(CheckStream(rec, "chat", c.model, func(yield func(fantasy.Event, error) bool) {
			for _, ev := range evs {
				if !yield(ev, nil) {
					return
				}
			}
		}))
		if ok := len(rec.errs) == 0; ok != c.ok {
			t.Errorf("%+v: failures %q", c, rec.errs)
		}
	}
}

// Check's Model does not hide the model it wraps: Describe finds it.
func TestCheckUnwraps(t *testing.T) {
	f := &Fake{API: "fake-api"}
	if d := fantasy.Describe(Check(t, "fake", f)); d.API != "fake-api" {
		t.Errorf("Describe through Check: %+v", d)
	}
}

// Turn.Info and Turn.FinishInfo reach the stream as given, with the
// defaults filled in where they leave fields empty.
func TestFakeInfo(t *testing.T) {
	turn := Turn{
		Parts:      []fantasy.Part{fantasy.TextPart("a")},
		Info:       &fantasy.ResponseInfo{Header: http.Header{"X-Prism-Model-Id": {"m"}}},
		Finish:     fantasy.FinishUnknown,
		FinishInfo: &fantasy.ResponseInfo{FinishRaw: "MALFORMED_FUNCTION_CALL", FinishMessage: "bad call"},
	}
	f := &Fake{Reply: func(_ context.Context, _ int, _ *fantasy.Request) Turn { return turn }}
	r, err := fantasy.Generate(t.Context(), f, &fantasy.Request{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	i := r.Info
	if r.Finish != fantasy.FinishUnknown {
		t.Errorf("scripted FinishUnknown came out as %v", r.Finish)
	}
	if i.ID != "fake-1" || i.Model != "m" || i.Header.Get("X-Prism-Model-Id") != "m" || i.FinishRaw != "MALFORMED_FUNCTION_CALL" || i.FinishMessage != "bad call" {
		t.Errorf("info %+v", i)
	}
	r, err = fantasy.Generate(t.Context(), f, &fantasy.Request{Model: "m"})
	if err != nil || r.Info.ID != "fake-2" {
		t.Errorf("second call: %+v %v", r.Info, err)
	}
}

// Reply sees the call's context, and Seq builds the same stream for a
// model that is not a Fake.
func TestFakeReplyContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	f := &Fake{Reply: func(c context.Context, n int, _ *fantasy.Request) Turn {
		if n == 0 && c != ctx {
			t.Error("Reply got a context other than the call's")
		}
		cancel()
		return Turn{Parts: []fantasy.Part{fantasy.TextPart("too late")}}
	}}
	_, err := fantasy.Text(ctx, f, &fantasy.Request{Model: "m"})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("got %v, want the cancellation Reply made", err)
	}
	if _, err := fantasy.Text(t.Context(), f, &fantasy.Request{Model: "m"}); err != nil {
		t.Errorf("second call: %v", err)
	}
}
