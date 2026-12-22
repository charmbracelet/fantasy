// Package object asks a model for structured output: a JSON object that
// matches a schema, decoded into a Go type.
//
//	res, err := object.Generate[Recipe](ctx, model, object.Call{
//		Request: fantasy.Request{Model: "gpt-5", Messages: []fantasy.Message{fantasy.User("a lasagna")}},
//	})
//
// A [Call] carries a request template, which is cloned for every attempt
// and never changed, and how to ask: the provider's native structured
// output ([ModeNative]), a forced tool call ([ModeTool]) or instructions
// in the system prompt ([ModeText]). [ModeAuto] tries native output and
// falls back to a tool when the provider silently ignores it.
//
// A reply is accepted only when it is JSON that decodes strictly: no
// members the schema does not name, none of its required members missing,
// no null where the schema does not allow one, then the type's own
// Validate() error method, if *T has one (or T itself, when it is a
// pointer and the reply is not null), and [Call.Validate]. A reply
// that is not JSON, or cannot be decoded, is repaired once ([Call.Repair]).
// A reply that still fails is asked for again when [Call.Retries] allows,
// with the reply and what was wrong with it added to the conversation.
// Whatever happens, the error carries the usage of every attempt: see
// [Error].
//
// Images and any other parts ride in Call.Request like in any request.
//
// [Stream] does the same while folding the reply's deltas into partial
// objects as they arrive. The package imports only fantasy, schema,
// jsonrepair and internal/jsonshape, so it adds no API client to a binary.
package object

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"strings"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/jsonrepair"
)

// Mode says how the model is asked for the object.
type Mode uint8

const (
	// ModeAuto tries ModeNative and falls back to ModeTool, once, when the
	// native reply is not one JSON value of the schema's root kind: empty,
	// prose, a code fence, cut off. That is what a provider that ignores
	// the output format sends. A reply that is JSON but breaks the schema
	// is a failed attempt, not a reason to fall back. With a schema whose
	// root is not an object there is no tool to fall back to, and ModeAuto
	// is ModeNative.
	ModeAuto Mode = iota
	// ModeNative sets Request.Output: the provider constrains the reply to
	// the schema, and the object is the reply's text.
	ModeNative
	// ModeTool adds a tool whose input schema is the schema and forces the
	// model to call it; the object is that call's input. It works with
	// every API that has tools, and needs a schema whose root is an object.
	ModeTool
	// ModeText puts the schema in the system prompt and reads the object
	// from the reply's text. It needs nothing from the provider and
	// trusts the model most. Native and text mode take any root: an
	// object, an array or a scalar.
	ModeText
)

func (m Mode) String() string {
	switch m {
	case ModeAuto:
		return "auto"
	case ModeNative:
		return "native"
	case ModeTool:
		return "tool"
	case ModeText:
		return "text"
	}
	return fmt.Sprintf("Mode(%d)", m)
}

// RepairFunc may turn a reply that failed into one that passes. raw is the
// model's exact reply, err why it failed. It returns the replacement and
// true, or false to give up. It is called at most once per attempt, and
// the replacement is checked like any reply.
type RepairFunc func(ctx context.Context, raw jsontext.Value, err error) (jsontext.Value, bool)

// JSONRepair is the default RepairFunc of ModeTool and ModeText. It
// removes one code fence around a valid JSON value of any kind, and fixes
// what jsonrepair fixes in an object: prose around it, trailing commas,
// single quotes, comments and the like. It refuses truncated and ambiguous
// text.
func JSONRepair(_ context.Context, raw jsontext.Value, _ error) (jsontext.Value, bool) {
	// A fence around the whole reply: the rest of its opening line names
	// the language.
	s := bytes.TrimSpace(raw)
	line, end := bytes.IndexByte(s, '\n'), len(s)-3
	if line >= 0 && line < end && string(s[:3]) == "```" && string(s[end:]) == "```" && !bytes.ContainsAny(s[3:line], `[]{}",`) {
		if v := jsontext.Value(bytes.TrimSpace(s[line+1 : end])); v.IsValid() {
			return v, true
		}
	}
	out, ok := jsonrepair.Repair(raw)
	if !ok {
		return nil, false
	}
	return out, true
}

// Call is one request for an object. A Call that cannot mean what it says
// is refused with an ErrInvalidRequest error before anything is sent: a Mode
// that is not one of the constants, a Name outside letters, digits, _ and -
// (at most 64), a Request that already has a tool of that name or sets
// ToolChoice while the mode forces its own, and ModeTool with a schema
// whose root is not an object.
type Call struct {
	// Request is the template: its model, messages (images included),
	// system prompt, tools, limits and options. Every attempt sends a
	// clone of it with the mode's changes: Output (native), a tool and a
	// named ToolChoice (tool), or the schema appended to System (text).
	// A retry also adds to Messages (see Retries).
	// The template and the Option values it holds are never modified. Its
	// own Output is ignored; Tools, kept in native and text mode, stay in
	// tool mode beside the object's tool.
	Request fantasy.Request
	// Schema is a complete JSON Schema for the object. Generate derives
	// one from T with schema.Generate when it is empty; GenerateValue
	// requires it. Streaming and validation understand types, properties,
	// required, additionalProperties, items, anyOf, oneOf, allOf and local
	// $refs; other keywords are the provider's to enforce.
	Schema jsontext.Value
	// Name names the schema to the provider (the tool name, the output
	// name): letters, digits, underscores and dashes. It defaults to
	// "object".
	Name string
	Mode Mode
	// Repair fixes a reply that fails in form, not in content: it is not
	// JSON of the root's kind, or it is valid JSON that the Go type refuses
	// to decode. It is tried once per attempt. A reply that breaks the
	// schema or Validate is never repaired: only another attempt can fix a
	// model's mistake in content. nil means the mode's default: JSONRepair
	// for ModeTool and ModeText, none for ModeNative, whose text should
	// already be exactly JSON. Set DisableRepair to take every reply
	// exactly as sent. Result.Repaired and Error.Repaired say when it was
	// used.
	Repair RepairFunc
	// DisableRepair turns off repair, including the mode's default.
	DisableRepair bool
	// Retries is how many more times the call may be sent when replies
	// fail; zero (or less) means one call and no retry. Each retry sends
	// the conversation so far: after the template's messages come every
	// rejected reply and the error that rejected it, as an error result for
	// a tool call and as a user message otherwise. What Validate returns is
	// thus read by the model: say what to fix. ModeAuto's one fallback is
	// not a retry of this budget, though Result.Attempts counts it, and
	// says nothing of the reply it replaces.
	Retries int
	// Validate checks the decoded object's JSON, for rules a schema cannot
	// state. A non-nil error fails the attempt like a malformed reply. When
	// *T has a Validate() error method, Generate and Stream call it first,
	// with the same effect; a pointer T such as *Dog has its method called
	// on the decoded pointer, unless the reply was null. GenerateValue has
	// no T.
	Validate func(jsontext.Value) error
}

// Result is a successful call.
type Result[T any] struct {
	Object T
	// Raw is the JSON Object was decoded from: the model's exact bytes
	// (trimmed of surrounding whitespace) when they were valid, else what
	// Repair returned. It is never re-marshalled from Object.
	Raw jsontext.Value
	// Usage is the sum over every attempt, failed ones included.
	Usage fantasy.Usage
	// Finish and Info are those of the accepted attempt. A reply cut off
	// by the token limit that is nonetheless a complete, valid object is
	// returned, with Finish == FinishLength.
	Finish fantasy.FinishReason
	Info   fantasy.ResponseInfo
	// Attempts is how many times the model was called.
	Attempts int
	// Repaired says Object was decoded from Repair's output, not from the
	// model's own bytes.
	Repaired bool
}

// ErrNoObject is wrapped by every failure of this package: the call did
// not produce an acceptable object. [Error] says why.
var ErrNoObject = errors.New("object: no object generated")

// ErrTruncated is the Cause of a reply cut off by the token limit that is
// not a complete object. Such a reply is never repaired or retried: the
// same request would be cut off again.
var ErrTruncated = errors.New("object: reply cut off by the token limit")

// Error is the failure of a call. errors.Is(err, ErrNoObject) holds for
// every Error; Cause is the specific reason (the last attempt's), found
// with errors.Is and errors.As too: an API *fantasy.Error, one of kind
// ErrContentFilter for a reply the provider blocked, ErrTruncated, a
// context error, or what decoding or Validate said. A failure never
// loses the cost: Usage sums every attempt.
type Error struct {
	// Raw is the last reply as the model sent it (the text, or the tool
	// call's input), possibly not JSON; nil when there was none.
	Raw jsontext.Value
	// Cause is why the last attempt failed.
	Cause error
	// Usage is the sum over all attempts.
	Usage fantasy.Usage
	// Finish is the last attempt's finish reason.
	Finish fantasy.FinishReason
	// Attempts is how many times the model was called.
	Attempts int
	// Repaired says the last attempt's reply was repaired and still failed.
	Repaired bool
}

func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString(ErrNoObject.Error())
	fmt.Fprintf(&b, " (%d attempt", e.Attempts)
	if e.Attempts != 1 {
		b.WriteByte('s')
	}
	b.WriteByte(')')
	if e.Cause != nil {
		b.WriteString(": ")
		b.WriteString(e.Cause.Error())
	}
	return b.String()
}

// Unwrap returns ErrNoObject and Cause.
func (e *Error) Unwrap() []error {
	if e.Cause == nil {
		return []error{ErrNoObject}
	}
	return []error{ErrNoObject, e.Cause}
}
