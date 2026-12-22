package wire

import (
	"encoding/json/jsontext"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy/v2"
)

func TestAnnotateError(t *testing.T) {
	h := http.Header{"X-Request-Id": {"r1"}}
	fe := &fantasy.Error{Kind: fantasy.ErrTransient}
	if got := AnnotateError(fe, h).(*fantasy.Error); got.Header == nil || got.RequestID != "r1" {
		t.Errorf("annotated: %+v", got)
	}
	// What the error already carries stays.
	keep := &fantasy.Error{Header: http.Header{"X": {"y"}}, RequestID: "own"}
	if got := AnnotateError(keep, h).(*fantasy.Error); got.RequestID != "own" || got.Header.Get("X") != "y" {
		t.Errorf("kept: %+v", got)
	}
	plain := errors.New("plain")
	if got := AnnotateError(plain, h); got != plain {
		t.Errorf("not a fantasy error: %v", got)
	}
}

func TestTrailer(t *testing.T) {
	if got := Trailer(nil); got != nil {
		t.Errorf("nil response: %v", got)
	}
	if got := Trailer(&http.Response{}); got != nil {
		t.Errorf("no trailer: %v", got)
	}
	tr := http.Header{"X-Trail": {"t"}}
	if got := Trailer(&http.Response{Trailer: tr}); len(got) != 1 {
		t.Errorf("trailer: %v", got)
	}
}

func TestFinishInfo(t *testing.T) {
	var fin fantasy.ResponseInfo
	if got := FinishInfo(&fin, "", "", nil, nil, false); got != nil {
		t.Errorf("empty finish info: %+v", got)
	}
	extra := map[string]jsontext.Value{"k": jsontext.Value(`1`)}
	got := FinishInfo(&fin, "stop", "msg", http.Header{"T": {"v"}}, extra, true)
	if got != &fin || got.FinishRaw != "stop" || got.FinishMessage != "msg" || got.Trailer == nil || string(got.Extra["k"]) != "1" {
		t.Errorf("captured: %+v", got)
	}
	got = FinishInfo(&fin, "stop", "", nil, extra, false)
	if got.Extra != nil || got.FinishRaw != "stop" {
		t.Errorf("not captured: %+v", got)
	}
	if got = FinishInfo(&fin, "", "", nil, extra, false); got == nil {
		t.Error("extra alone is reported")
	}
}

func TestFinishToolCall(t *testing.T) {
	for _, c := range []struct {
		name  string
		args  string
		cut   bool
		input string
		bad   bool
	}{
		{"object", `{"a":1}`, false, `{"a":1}`, false},
		{"empty", ``, false, `{}`, false},
		{"blank", " \n\t", false, `{}`, false},
		{"cut blank", ` `, true, `" "`, true},
		{"malformed", `{"a":`, false, `"{\"a\":"`, true},
		{"cut object", `{"a":1}`, true, `"{\"a\":1}"`, true},
		{"cut empty", ``, true, `""`, true},
	} {
		tc := &fantasy.ToolCall{}
		FinishToolCall(tc, []byte(c.args), c.cut)
		if string(tc.Input) != c.input || tc.Invalid != c.bad {
			t.Errorf("%s: input %q invalid %v, want %q %v", c.name, tc.Input, tc.Invalid, c.input, c.bad)
		}
	}
}

func TestInvalidToolInput(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{`{"a":`, `"{\"a\":"`},
		{`{"a":1}`, `"{\"a\":1}"`},
		{`"partial"`, `"partial"`}, // already the partial-arguments string
		{`"`, `"\""`},              // not valid JSON: quoted again
	} {
		tc := &fantasy.ToolCall{Input: jsontext.Value(c.in)}
		InvalidToolInput(tc)
		if !tc.Invalid || string(tc.Input) != c.want {
			t.Errorf("InvalidToolInput(%s): %s invalid=%v, want %s", c.in, tc.Input, tc.Invalid, c.want)
		}
	}
}

func TestToolArguments(t *testing.T) {
	for _, c := range []struct {
		name  string
		input string
		bad   bool
		want  string
	}{
		{"object", `{"a":1}`, false, `{"a":1}`},
		{"empty", ``, false, `{}`},
		{"blank", "  ", false, `{}`},
		{"invalid replays partial text", `"{\"a\":"`, true, `{"a":`},
		{"invalid empty", ``, true, `{}`},
	} {
		tc := &fantasy.ToolCall{Input: jsontext.Value(c.input), Invalid: c.bad}
		if got := ToolArguments(tc); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestOptions(t *testing.T) {
	type opts struct{ v int }
	// fakeOption is the Option marker; the real types live in the api
	// packages, and Options is generic over them.
	req := &fantasy.Request{}
	own := &optionType{v: 1}
	req.SetOption(own)
	if got := Options(req, &optionType{v: 2}); got != own {
		t.Errorf("request's own: %+v", got)
	}
	req = &fantasy.Request{}
	if got := Options(req, &optionType{v: 2}); got.v != 2 {
		t.Errorf("defaults: %+v", got)
	}
	req = &fantasy.Request{}
	if got := Options(req, (*optionType)(nil)); got == nil || got.v != 0 {
		t.Errorf("zero: %+v", got)
	}
}

type optionType struct{ v int }

func (*optionType) API() string { return "x" }

func TestOpenAIEffort(t *testing.T) {
	for e, w := range map[fantasy.Effort]string{
		fantasy.EffortDefault: "",
		fantasy.EffortNone:    "none",
		fantasy.EffortMinimal: "minimal",
		fantasy.EffortLow:     "low",
		fantasy.EffortMedium:  "medium",
		fantasy.EffortHigh:    "high",
		fantasy.EffortXHigh:   "xhigh",
		fantasy.EffortMax:     "xhigh",
	} {
		if got := OpenAIEffort(e); got != w {
			t.Errorf("OpenAIEffort(%v) = %q, want %q", e, got, w)
		}
	}
}

func TestAnthropicBudget(t *testing.T) {
	for e, w := range map[fantasy.Effort]int{
		fantasy.EffortDefault: 8192,
		fantasy.EffortNone:    8192,
		fantasy.EffortMinimal: MinThinkingBudget,
		fantasy.EffortLow:     2048,
		fantasy.EffortMedium:  8192,
		fantasy.EffortHigh:    16384,
		fantasy.EffortXHigh:   24576,
		fantasy.EffortMax:     32768,
	} {
		if got := AnthropicBudget(e); got != w {
			t.Errorf("AnthropicBudget(%v) = %d, want %d", e, got, w)
		}
	}
}

func TestCacheTTL(t *testing.T) {
	for _, c := range []struct {
		h    *fantasy.CacheHint
		want string
	}{
		{nil, ""},
		{&fantasy.CacheHint{}, ""},
		{&fantasy.CacheHint{TTL: time.Minute}, "5m"},
		{&fantasy.CacheHint{TTL: 5 * time.Minute}, "5m"},
		{&fantasy.CacheHint{TTL: 10 * time.Minute}, "1h"},
		{&fantasy.CacheHint{TTL: time.Hour}, "1h"},
	} {
		if got := CacheTTL(c.h); got != c.want {
			t.Errorf("CacheTTL(%+v) = %q, want %q", c.h, got, c.want)
		}
	}
}

func TestDataURI(t *testing.T) {
	if got := DataURI("image/png", []byte("hi")); got != "data:image/png;base64,aGk=" {
		t.Errorf("data URI: %q", got)
	}
	if got := DataURI("text/plain", nil); !strings.HasPrefix(got, "data:text/plain;base64,") {
		t.Errorf("empty data URI: %q", got)
	}
}
