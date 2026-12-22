package chatcompletions

import (
	"encoding/json/jsontext"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/wire"
)

// normalizeToolInput turns streamed arguments into fantasy.ToolCall.Input.
// Empty or blank arguments mean {}. Arguments that do not parse
// (truncated, malformed) become a JSON string and invalid is true, so the
// text survives and nothing runs it as an object. So does a call the turn
// ended inside (cut), whatever its arguments look like: an empty one was
// stopped before its first argument and is not a call without any.
//
//go:noinline // not hot; inlined copies cost binary size
func normalizeToolInput(args string, cut bool) (in jsontext.Value, invalid bool) {
	var tc fantasy.ToolCall
	wire.FinishToolCall(&tc, []byte(args), cut)
	return tc.Input, tc.Invalid
}

// wireArguments is the inverse: the arguments string to send back for tc.
// An invalid call replays the model's raw text, as it was streamed. The
// server codecs call it too.
func wireArguments(tc *fantasy.ToolCall) string { return wire.ToolArguments(tc) }
