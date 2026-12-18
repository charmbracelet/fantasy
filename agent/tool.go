package agent

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"reflect"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/schema"
)

// Error messages reach the model as tool results, so they read as prose.
var (
	// ErrHalt ends the run after the current step. Wrap it to give the
	// model a reason: fmt.Errorf("blocked by hook: %w", agent.ErrHalt).
	ErrHalt = errors.New("halted")
	// ErrDenied is what Confirm should return when the app says no.
	ErrDenied = errors.New("permission denied")
	// ErrTruncated answers tool calls from a response that was cut off.
	ErrTruncated = errors.New("tool call not run: the response was cut off, so its input may be incomplete")
	// ErrPending means a step was asked for while tool calls are unanswered.
	ErrPending = errors.New("agent: tool calls are still pending")
	// ErrStopped means the caller's yield returned false.
	ErrStopped = errors.New("agent: stopped by caller")

	errNoConfirmer  = &denial{reason: "permission denied: nobody is available to approve this"}
	errInvalidInput = errors.New("invalid tool input: not valid JSON")
	errNotObject    = errors.New("invalid tool input: not a JSON object")
)

// Result is what a tool returns. Parts (text and file parts) go to the
// model; Meta stays with the app and is never sent.
type Result struct {
	Parts []fantasy.Part
	Meta  any
}

// Text returns a result holding one text part.
func Text(s string) Result { return Result{Parts: []fantasy.Part{fantasy.TextPart(s)}} }

// RunFunc runs a tool call. A returned error reaches the model as an error
// result: err.Error(), or the returned Parts when there are any.
type RunFunc func(ctx context.Context, call fantasy.ToolCall) (Result, error)

// Middleware wraps a tool's Run, like net/http handler middleware.
type Middleware func(RunFunc) RunFunc

// Tool is an executable tool. A nil Run means the app answers its calls
// itself: they stay pending until State.Resolve.
type Tool struct {
	Name        string
	Description string
	// Schema is the JSON Schema of the input, which must be an object:
	// every provider API requires object tool inputs. Never mutated.
	Schema jsontext.Value
	// Parallel tools may run alongside other calls; others run one at a
	// time, in call order.
	Parallel bool
	Run      RunFunc
	// Cache marks a cache breakpoint after this tool's spec, as
	// fantasy.ToolSpec.Cache does.
	Cache *fantasy.CacheHint
}

// Spec describes t to the model.
func (t Tool) Spec() fantasy.ToolSpec {
	return fantasy.ToolSpec{Name: t.Name, Description: t.Description, Schema: t.Schema, Cache: t.Cache}
}

// With returns a copy of t with mw applied; the first wraps outermost.
func (t Tool) With(mw ...Middleware) Tool {
	for i := len(mw) - 1; i >= 0; i-- {
		t.Run = mw[i](t.Run)
	}
	return t
}

// NewTool builds a tool from a typed function. Its schema is generated
// from In, the call input is decoded into In, and a string output becomes
// a text result. It panics if In is not a struct or string-keyed map, since
// tool inputs are JSON objects, or if In cannot be described (see schema.For).
func NewTool[In any, Out string | Result](name, desc string, fn func(ctx context.Context, in In) (Out, error)) Tool {
	if !objectType(reflect.TypeFor[In]()) {
		panic(fmt.Sprintf("agent.NewTool %q: input type %v is not a JSON object", name, reflect.TypeFor[In]()))
	}
	return Tool{Name: name, Description: desc, Schema: schema.For[In](), Run: func(ctx context.Context, c fantasy.ToolCall) (Result, error) {
		var in In
		if len(c.Input) > 0 {
			if err := json.Unmarshal(c.Input, &in); err != nil {
				return Result{}, fmt.Errorf("invalid input: %w", err)
			}
		}
		out, err := fn(ctx, in)
		switch v := any(out).(type) {
		case string:
			if v == "" {
				return Result{}, err
			}
			return Text(v), err
		case Result:
			return v, err
		}
		panic("unreachable")
	}}
}

// Verdict is a Policy's answer.
type Verdict uint8

const (
	Allow Verdict = iota
	Deny          // the model sees Reason as an error result
	Defer         // the call stays pending until State.Resolve or a later Run
)

// Decision is the outcome of a Policy for one call.
type Decision struct {
	Verdict Verdict
	Reason  string
	// Input, when non-nil, replaces the call input before the tool runs.
	Input jsontext.Value
	// Halt with Deny ends the run after this step.
	Halt bool
}

type denial struct {
	reason string
	halt   bool
}

func (d *denial) Error() string { return d.reason }

func (d *denial) Is(target error) bool {
	return target == ErrDenied || d.halt && target == ErrHalt
}

func deny(d Decision) error {
	if d.Reason == "" {
		d.Reason = ErrDenied.Error()
	}
	return &denial{reason: d.Reason, halt: d.Halt}
}

type confirmKey struct{}

type confirmFunc func(ctx context.Context, request any) error

// WithConfirmer returns a context whose Confirm calls fn, for running tools
// outside an agent (an MCP server, a test).
func WithConfirmer(ctx context.Context, fn func(ctx context.Context, request any) error) context.Context {
	return context.WithValue(ctx, confirmKey{}, confirmFunc(fn))
}

// Confirm asks the app to approve something a tool is about to do. request
// is whatever the tool wants to show (a diff, a command). It returns nil on
// yes and, by convention, an error wrapping ErrDenied on no.
//
// With no confirmer installed (no Agent.Confirm, none from WithConfirmer
// or an enclosing agent) it denies, returning an error that wraps
// ErrDenied: a tool that asks has something worth asking about, and an
// agent nested inside a tool, or a tool run where nobody can answer, must
// not take silence as consent. Install a confirmer that returns nil to
// allow everything.
func Confirm(ctx context.Context, request any) error {
	if f, _ := ctx.Value(confirmKey{}).(confirmFunc); f != nil {
		return f(ctx, request)
	}
	return errNoConfirmer
}

// toolResult turns a tool's output into what the model sees.
func toolResult(c fantasy.ToolCall, r Result, err error) fantasy.ToolResult {
	tr := fantasy.ToolResult{CallID: c.ID, Name: c.Name, Parts: r.Parts}
	if err != nil {
		tr.IsError = true
		if len(tr.Parts) == 0 {
			tr.Parts = []fantasy.Part{fantasy.TextPart(err.Error())}
		}
	}
	return tr
}

func objectType(t reflect.Type) bool {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t.Kind() == reflect.Struct || t.Kind() == reflect.Map && t.Key().Kind() == reflect.String
}
