package chatcompletions

import (
	"encoding/json/jsontext"
	"strings"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/wire"
)

// normalizeToolInput turns streamed arguments into fantasy.ToolCall.Input.
// Empty or blank arguments mean {}. Arguments that do not parse
// (truncated, malformed) become a JSON string and invalid is true, so the
// text survives and nothing runs it as an object.
func normalizeToolInput(args string) (in jsontext.Value, invalid bool) {
	if strings.TrimSpace(args) == "" {
		return jsontext.Value("{}"), false
	}
	if v := jsontext.Value(args); v.IsValid() {
		return v, false
	}
	q, _ := jsontext.AppendQuote(nil, args)
	return q, true
}

// wireArguments is the inverse: the arguments string to send back for tc.
// An invalid call replays the model's raw text, as it was streamed. The
// server codecs call it too.
func wireArguments(tc *fantasy.ToolCall) string { return wire.ToolArguments(tc) }
