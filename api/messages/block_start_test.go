package messages

import (
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/fantasytest"
)

const evEnd = `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3}}`

func readChecked(t *testing.T, events ...string) *fantasy.Response {
	t.Helper()
	m := fantasytest.Check(t, API, client(&fake{body: sseBody(events...)}))
	r, err := fantasy.Generate(t.Context(), m, &fantasy.Request{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// TestStreamContentAtBlockStart: text and thinking that content_block_start
// carries are deltas like the rest, so a gateway that streams them on writes
// the text once.
func TestStreamContentAtBlockStart(t *testing.T) {
	r := readChecked(t, evStart,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"let ","signature":"SIG"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"me"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":"hello"}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":" world"}}`,
		`{"type":"content_block_stop","index":1}`, evEnd, evStop)
	if r.Message.Parts[0].Reasoning.Text != "let me" || r.Text() != "hello world" {
		t.Fatalf("read %s", mustJSON(r.Message))
	}
	m := client(&fake{body: sseBody(evStart,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"hello"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":" world"}}`,
		`{"type":"content_block_stop","index":0}`, evEnd, evStop)})
	var events []fantasy.Event
	for ev, err := range m.Stream(t.Context(), &fantasy.Request{Model: "claude-x"}) {
		if err != nil {
			t.Fatal(err)
		}
		events = append(events, ev)
	}
	wire, again := serverStream(t, events, EncodeOptions{})
	if got := gather(t, again).Text(); got != "hello world" {
		t.Errorf("sent on as %q:\n%s", got, wire)
	}
}

// TestStreamToolInputAtBlockStart: the input some compatible servers send
// whole with content_block_start is the call's, unless deltas bring it.
func TestStreamToolInputAtBlockStart(t *testing.T) {
	start := func(input string) string {
		return `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"t","name":"f","input":` + input + `}}`
	}
	const delta, stop = `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"a\":1}"}}`, `{"type":"content_block_stop","index":0}`
	for name, tc := range map[string]struct {
		events []string
		want   string
	}{
		"at start":           {[]string{start(`{"a": 1}`), stop}, `{"a": 1}`},
		"at start and later": {[]string{start(`{"a":1}`), delta, stop}, `{"a":1}`},
		"spaced empty":       {[]string{start(`{ }`), delta, stop}, `{"a":1}`},
		"none":               {[]string{start(`{}`), stop}, `{}`},
		"null":               {[]string{start(`null`), stop}, `{}`},
	} {
		t.Run(name, func(t *testing.T) {
			calls := readChecked(t, append(append([]string{evStart}, tc.events...), evEnd, evStop)...).Message.ToolCalls()
			if len(calls) != 1 || calls[0].Invalid || string(calls[0].Input) != tc.want {
				t.Errorf("calls %s, want input %s", mustJSON(calls), tc.want)
			}
		})
	}
}

// TestStreamEmptyData: a data line with nothing in it is no event.
func TestStreamEmptyData(t *testing.T) {
	r := readChecked(t, evStart, "", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`, "  ",
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`,
		`{"type":"content_block_stop","index":0}`, evEnd, "", evStop)
	if r.Text() != "hi" {
		t.Errorf("text %q", r.Text())
	}
}

// TestServerStreamRuneCutAtPartEnd: half a rune that ends a part's whole text
// goes out with it. No later event of the part can, once its block stopped.
func TestServerStreamRuneCutAtPartEnd(t *testing.T) {
	text := fantasy.TextPart("ab\xe2\x82")
	var out strings.Builder
	e := NewStreamEncoder(&out, EncodeOptions{ID: "x", Model: "m"})
	for _, ev := range []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{}},
		{Kind: fantasy.EventPartStart, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventTextDelta, Delta: "a"},
		{Kind: fantasy.EventPartEnd, Part: &text},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
	} {
		if err := e.Event(ev); err != nil {
			t.Fatal(err)
		}
	}
	const want = "message_start content_block_start content_block_delta content_block_delta content_block_stop message_delta message_stop"
	if got := strings.Join(wireEvents(t, []byte(out.String())), " "); got != want {
		t.Errorf("events %s\nwant   %s", got, want)
	}
	if got := gather(t, serverEvents(t, []byte(out.String()), true, "m")).Text(); got != "ab\ufffd\ufffd" {
		t.Errorf("text %q", got)
	}
}
