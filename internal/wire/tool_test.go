package wire

import (
	"cmp"
	"encoding/json/jsontext"
	"errors"
	"maps"
	"net/http"
	"reflect"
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
		{"null", `null`, false, `{}`, false},
		{"spaced null", " null\n", false, `{}`, false},
		{"cut null", `null`, true, `"null"`, true},
		{"half null", `nul`, false, `"nul"`, true},
		{"two nulls", `null null`, false, `"null null"`, true},
		{"number", `123`, false, `"123"`, true},
		{"array", `[1]`, false, `"[1]"`, true},
		{"string", `"{}"`, false, `"\"{}\""`, true},
		{"spaced object", ` {"a":1}`, false, ` {"a":1}`, false},
		{"two objects", `{}{}`, false, `"{}{}"`, true},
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

// optionType is the Option marker; the real types live in the api packages,
// and Options is generic over them.
type optionType struct {
	Flag  bool
	Name  string
	Ptr   *int
	List  []string
	Extra map[string]jsontext.Value
}

func (*optionType) API() string { return "x" }

func fillOption(own, defaults *optionType) {
	own.Flag = own.Flag || defaults.Flag
	own.Name = cmp.Or(own.Name, defaults.Name)
	own.Ptr = cmp.Or(own.Ptr, defaults.Ptr)
	if own.List == nil {
		own.List = defaults.List
	}
	own.Extra = MergeExtra(own.Extra, defaults.Extra)
}

// TestOptions: a request's own option is laid over the client's field by
// field, and neither is written to.
func TestOptions(t *testing.T) {
	one, two := 1, 2
	client := func() *optionType {
		return &optionType{Flag: true, Name: "client", Ptr: &one, List: []string{"a"},
			Extra: map[string]jsontext.Value{"k": jsontext.Value("1"), "c": jsontext.Value("1")}}
	}
	for _, c := range []struct {
		name           string
		own, def, want *optionType
	}{
		{"neither", nil, nil, &optionType{}},
		{"defaults alone", nil, client(), client()},
		{"own alone", &optionType{Name: "own"}, nil, &optionType{Name: "own"}},
		{"own over zero defaults", &optionType{Name: "own"}, &optionType{}, &optionType{Name: "own"}},
		{"zero own keeps defaults", &optionType{}, client(), client()},
		{"one field", &optionType{Name: "own"}, client(), func() *optionType { o := client(); o.Name = "own"; return o }()},
		{"every field", &optionType{Flag: true, Name: "own", Ptr: &two, List: []string{"b"}, Extra: map[string]jsontext.Value{"k": jsontext.Value("2"), "r": jsontext.Value("2")}}, client(),
			&optionType{Flag: true, Name: "own", Ptr: &two, List: []string{"b"}, Extra: map[string]jsontext.Value{"k": jsontext.Value("2"), "r": jsontext.Value("2"), "c": jsontext.Value("1")}}},
		{"empty list replaces", &optionType{List: []string{}}, client(), func() *optionType { o := client(); o.List = []string{}; return o }()},
	} {
		t.Run(c.name, func(t *testing.T) {
			req := &fantasy.Request{}
			if c.own != nil {
				req.SetOption(c.own)
			}
			var own, def optionType
			if c.own != nil {
				own = *c.own
				own.Extra = maps.Clone(own.Extra)
			}
			if c.def != nil {
				def = *c.def
				def.Extra = maps.Clone(def.Extra)
			}
			if got := Options(req, c.def, fillOption); !reflect.DeepEqual(got, c.want) {
				t.Errorf("got %+v, want %+v", got, c.want)
			}
			if c.own != nil && !reflect.DeepEqual(c.own, &own) || c.def != nil && !reflect.DeepEqual(c.def, &def) {
				t.Errorf("an input was written to: own %+v, defaults %+v", c.own, c.def)
			}
		})
	}
}

func TestOpenAIEffort(t *testing.T) {
	for e, w := range map[fantasy.Effort]string{
		fantasy.EffortAuto:    "",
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
		fantasy.EffortAuto:    8192,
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

// TestMergeExtraTyped: a member the request sets through a typed field drops
// the client's Extra of that name, not the request's own, and writes to
// neither map.
func TestMergeExtraTyped(t *testing.T) {
	def := map[string]jsontext.Value{"a": jsontext.Value("1"), "b": jsontext.Value("1"), "c": jsontext.Value("1")}
	own := map[string]jsontext.Value{"b": jsontext.Value("2")}
	got := MergeExtra(own, def, Typed(true, "a"), Typed(true, "b"), Typed(false, "c"))
	want := map[string]jsontext.Value{"b": jsontext.Value("2"), "c": jsontext.Value("1")}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if len(def) != 3 || len(own) != 1 {
		t.Errorf("an input was written to: %v %v", def, own)
	}
}
