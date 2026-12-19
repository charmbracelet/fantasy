package wire

import (
	"encoding/json/jsontext"
	"strings"

	"charm.land/fantasy/v2"
)

// FinishToolCall sets tc.Input and tc.Invalid from the arguments a stream
// accumulated. cut means the turn ended inside the call (max tokens, a
// stop reason that says so), which makes it Invalid whatever the text
// looks like; so does text that is not valid JSON. An Invalid call keeps
// its text as a JSON string, so a truncated call never looks like a valid
// {} one and nothing runs it as an object. No arguments at all mean {}.
//
// args is moved into the call, not copied: the caller must not reuse it.
func FinishToolCall(tc *fantasy.ToolCall, args []byte, cut bool) {
	tc.Input = args
	switch {
	case cut || len(args) > 0 && !jsontext.Value(args).IsValid():
		tc.Input, _ = jsontext.AppendQuote(nil, args)
		tc.Invalid = true
	case len(args) == 0:
		tc.Input = jsontext.Value("{}")
	}
}

// InvalidToolInput marks a call whose input is not the object the API
// sends (a cut-off or malformed call) Invalid, keeping the input as a JSON
// string. A valid JSON string is already that shape — what a server
// answering in this format writes for a call it cut off — so it is kept.
func InvalidToolInput(tc *fantasy.ToolCall) {
	if tc.Input.Kind() != '"' || !tc.Input.IsValid() {
		tc.Input, _ = jsontext.AppendQuote(nil, tc.Input)
	}
	tc.Invalid = true
}

// ToolArguments is the arguments string to send back for tc: the model's
// own text. An Invalid call replays the partial text it was cut off with,
// and a call with no arguments sends {}.
func ToolArguments(tc *fantasy.ToolCall) string {
	args := string(tc.Input)
	if tc.Invalid {
		if raw, err := jsontext.AppendUnquote(nil, tc.Input); err == nil {
			args = string(raw)
		}
	}
	if strings.TrimSpace(args) == "" {
		return "{}"
	}
	return args
}
