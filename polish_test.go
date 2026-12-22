package fantasy

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"net/http"
	"testing"
)

func TestEnumStrings(t *testing.T) {
	for _, tc := range []struct {
		v    interface{ String() string }
		want string
	}{
		{EffortAuto, "auto"}, {EffortNone, "none"}, {EffortXHigh, "xhigh"}, {EffortMax, "max"}, {EffortMax + 1, "Effort(8)"},
		{EventStart, "start"}, {EventToolInputDelta, "tool_input_delta"}, {EventKeepalive, "keepalive"}, {EventKind(0), "EventKind(0)"}, {EventKeepalive + 1, "EventKind(10)"},
		{ToolAuto, "auto"}, {ToolNone, "none"}, {ToolRequired, "required"}, {ToolNamed, "named"}, {ToolNamed + 1, "ToolChoiceMode(4)"},
		{FinishUnknown, "unknown"}, {FinishContentFilter, "content_filter"}, {FinishReason(0), "FinishReason(0)"}, {FinishContentFilter + 1, "FinishReason(6)"},
	} {
		if got := tc.v.String(); got != tc.want {
			t.Errorf("%T: %q, want %q", tc.v, got, tc.want)
		}
	}
}

func TestEffortText(t *testing.T) {
	for e, want := range []string{"", "none", "minimal", "low", "medium", "high", "xhigh", "max"} {
		b, err := Effort(e).MarshalText()
		if err != nil || string(b) != want {
			t.Errorf("marshal %d: %q, %v, want %q", e, b, err, want)
		}
		got := Effort(200)
		if err := got.UnmarshalText([]byte(want)); err != nil || got != Effort(e) {
			t.Errorf("unmarshal %q: %v, %v", want, got, err)
		}
	}
	if _, err := (EffortMax + 1).MarshalText(); err == nil {
		t.Error("marshaled a value that is no level")
	}
	for _, s := range []string{"auto", "High", "ultra", "high "} {
		e := EffortLow
		if err := e.UnmarshalText([]byte(s)); err == nil || e != EffortLow {
			t.Errorf("%q: %v, %v, want an error and the value kept", s, e, err)
		}
	}
}

// The zero FinishReason is unset, apart from FinishUnknown, as text too.
func TestFinishReasonText(t *testing.T) {
	for _, tc := range []struct {
		text string
		want FinishReason
	}{{"", 0}, {"unknown", FinishUnknown}, {"from the future", FinishUnknown}, {"stop", FinishStop}} {
		f := FinishLength
		if err := f.UnmarshalText([]byte(tc.text)); err != nil || f != tc.want {
			t.Errorf("%q: %v, %v", tc.text, f, err)
		}
	}
	if b, err := FinishReason(0).MarshalText(); err != nil || len(b) != 0 {
		t.Errorf("zero: %q, %v", b, err)
	}
}

func TestToolCallRawInput(t *testing.T) {
	for _, tc := range []struct {
		c    ToolCall
		want string
	}{
		{ToolCall{Input: jsontext.Value(`{"a":1}`)}, `{"a":1}`},
		{ToolCall{Input: jsontext.Value(`"a string"`)}, `"a string"`},
		{ToolCall{Input: jsontext.Value(`{"a":`), Invalid: true}, `{"a":`}, // not a JSON string: as is
		{ToolCall{Input: jsontext.Value(`"{\"a\":\"b\\n"`), Invalid: true}, `{"a":"b\n`},
	} {
		if got := tc.c.RawInput(); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.c.Input, got, tc.want)
		}
	}
}

func TestResponseInfoJSON(t *testing.T) {
	in := ResponseInfo{ID: "r", Model: "m", Header: http.Header{"Set-Cookie": {"secret"}}, Trailer: http.Header{"X": {"y"}},
		FinishRaw: "stop", FinishMessage: "why", Extra: map[string]jsontext.Value{"k": jsontext.Value("1")}}
	b, err := json.Marshal(in)
	if want := `{"id":"r","model":"m","finish_raw":"stop","finish_message":"why","extra":{"k":1}}`; err != nil || string(b) != want {
		t.Errorf("got %s, %v, want %s", b, err, want)
	}
}

// Text fails on a reply that is not all the model had to say, and still
// returns what arrived.
func TestTextIncomplete(t *testing.T) {
	part := TextPart("half")
	reply := func(f FinishReason) Model {
		return stream(Event{Kind: EventStart, Info: &ResponseInfo{}},
			Event{Kind: EventPartEnd, Part: &part}, Event{Kind: EventFinish, Finish: f, Info: &ResponseInfo{FinishMessage: "why"}})
	}
	for _, f := range []FinishReason{FinishStop, FinishUnknown, FinishToolCalls} {
		if s, err := Text(t.Context(), reply(f), &Request{}); err != nil || s != "half" {
			t.Errorf("%v: %q, %v", f, s, err)
		}
	}
	s, err := Text(t.Context(), reply(FinishLength), &Request{})
	if !errors.Is(err, ErrTruncated) || s != "half" {
		t.Errorf("length: %q, %v", s, err)
	}
	s, err = Text(t.Context(), reply(FinishContentFilter), &Request{})
	if !errors.Is(err, ErrContentFilter) || KindOf(err) != ErrContentFilter || err.Error() != "content_filter: why" || s != "half" {
		t.Errorf("content filter: %q, %v", s, err)
	}
}

func TestCloneParallelToolCalls(t *testing.T) {
	r := &Request{ParallelToolCalls: new(false), CaptureExtra: true}
	c := r.Clone()
	*c.ParallelToolCalls = true
	if *r.ParallelToolCalls || !c.CaptureExtra {
		t.Error("the clone shares ParallelToolCalls or lost CaptureExtra")
	}
}
