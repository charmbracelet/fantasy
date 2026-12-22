package agent

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"reflect"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonshape"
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
	// ErrMaxSteps means Run made Agent.MaxSteps model calls and the model
	// still wanted to go on. The State is complete: Run again to continue.
	ErrMaxSteps = errors.New("agent: step limit reached")
	// ErrPanic is wrapped by the error result of a tool, Policy or Repair
	// that panicked. The result is a *PanicError carrying the tool name
	// and the panic value; the run keeps going.
	ErrPanic = errors.New("agent: panic")
	// ErrBusy means Run or Step was called on a State that is already in
	// use: State is used by one Run at a time.
	ErrBusy = errors.New("agent: State is used by one Run at a time")

	errNoConfirmer  = &denial{reason: "permission denied: nobody is available to approve this"}
	errInvalidInput = errors.New("invalid tool input: not valid JSON")
	errNotObject    = errors.New("invalid tool input: not a JSON object")
)

// PanicError is the error result for a panic in a tool, Policy or Repair.
// It wraps ErrPanic and carries the tool name and the recovered value.
type PanicError struct {
	// Stage is what panicked: "tool", "policy" or "repair".
	Stage string
	Tool  string
	Value any
}

func (e *PanicError) Error() string {
	what := e.Stage + " " + e.Tool
	if e.Stage == "repair" {
		what = "repair of " + e.Tool
	}
	return fmt.Sprintf("%s panicked: %v", what, e.Value)
}

func (e *PanicError) Unwrap() error { return ErrPanic }

// contextError turns a context cancellation into a typed fantasy error so
// errors.Is(err, fantasy.ErrCanceled) and fantasy.KindOf agree. Other
// errors pass through unchanged, as does a *fantasy.Error of another kind
// while ctx is live: an http.Client.Timeout also matches
// context.DeadlineExceeded, and nobody canceled anything.
func contextError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		if e, ok := errors.AsType[*fantasy.Error](err); ok && (e.Kind == fantasy.ErrCanceled || ctx.Err() == nil) {
			return err
		}
		return &fantasy.Error{Kind: fantasy.ErrCanceled, Cause: err}
	}
	return err
}

// Result is what a tool returns. Parts (text and file parts) go to the
// model; Meta stays with the app and is never sent. Halt asks the agent
// to end the run after the current step, as ErrHalt does, while still
// answering the call with its Parts as a successful result (IsError is
// false): the model sees the output, and no further step runs.
type Result struct {
	Parts []fantasy.Part
	Meta  any
	Halt  bool
}

// Text returns a result holding one text part.
func Text(s string) Result { return Result{Parts: []fantasy.Part{fantasy.TextPart(s)}} }

// RunFunc runs a tool call. A returned error reaches the model as an error
// result: err.Error(), or the returned Parts when there are any. A panic
// is recovered and answered as an error result wrapping ErrPanic, carrying
// the tool name and panic value, so a buggy tool cannot crash the run.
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
	// Meta is app-owned metadata (an MCP server name, say). Spec ignores
	// it, it is never sent to a model, and With preserves it.
	Meta any
}

// Spec describes t to the model.
func (t Tool) Spec() fantasy.ToolSpec {
	return fantasy.ToolSpec{Name: t.Name, Description: t.Description, Schema: t.Schema, Cache: t.Cache}
}

// With returns a copy of t with mw applied; the first wraps outermost.
// If t.Run is nil (a tool whose calls stay pending for State.Resolve), With
// returns t unchanged: there is no function to wrap, and wrapping nil would
// turn a pending call into a panicking one.
func (t Tool) With(mw ...Middleware) Tool {
	if t.Run == nil || len(mw) == 0 {
		return t
	}
	for i := len(mw) - 1; i >= 0; i-- {
		t.Run = mw[i](t.Run)
	}
	return t
}

// NewTool builds a tool from a typed function. Its schema is generated
// from In and the call input is decoded into In.
//
// The output is chosen by the dynamic type of what fn returns:
//   - string: the text, as it is. Only the type string itself: a named
//     string type (type ID string) is any other type, so it is quoted JSON.
//   - Result: unchanged, its Parts, Meta and Halt included.
//   - *Result: as the Result it points to; nil is an empty result. Meta
//     stays with the app, as in a Result.
//   - any other type: the text of its JSON as encoding/json/v2 writes it, so
//     a []byte is a base64 string ("" when nil) and a nil pointer, slice or
//     map is null, [] or {}. Return a Result to send files.
//
// When fn fails, a string, Result or *Result it also returns is what the
// model sees in place of the error; other types are dropped. An empty string,
// an empty Result and a nil *Result leave the error's own text.
//
// Decoding is strict against the generated schema at every
// level: the input must be a JSON object, null and non-objects are
// rejected, unknown members are rejected naming the member, every nested
// object must carry its required members, and null is rejected wherever
// the schema does not allow null (type "null", a type list including
// "null", or an anyOf with a null branch). An empty input means the zero
// value only when In has no required fields. Errors become the tool's
// error result so the model can correct itself. It panics if In is not a
// struct or string-keyed map, since tool inputs are JSON objects, or if
// In cannot be described (see schema.For).
func NewTool[In, Out any](name, desc string, fn func(ctx context.Context, in In) (Out, error)) Tool {
	if !objectType(reflect.TypeFor[In]()) {
		panic(fmt.Sprintf("agent.NewTool %q: input type %v is not a JSON object", name, reflect.TypeFor[In]()))
	}
	sch := schema.For[In]()
	shape, err := jsonshape.Parse(sch)
	if err != nil {
		panic(fmt.Sprintf("agent.NewTool %q: invalid schema: %v", name, err))
	}
	return Tool{Name: name, Description: desc, Schema: sch, Run: func(ctx context.Context, c fantasy.ToolCall) (Result, error) {
		// A direct tool.Run call outside an agent has no enclosing batch
		// injecting the call, so do it here too.
		if _, ok := CallFromContext(ctx); !ok {
			ctx = withCall(ctx, c)
		}
		var in In
		if err := decodeToolInput(c.Input, shape, &in); err != nil {
			return Result{}, err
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
		case *Result:
			if v == nil {
				return Result{}, err
			}
			return *v, err
		}
		if err != nil {
			return Result{}, err // a zero Out would hide it from the model
		}
		// Deterministic, so equal outputs are equal bytes in history.
		b, err := json.Marshal(out, json.Deterministic(true))
		if err != nil {
			return Result{}, fmt.Errorf("encode tool output: %w", err)
		}
		return Text(string(b)), nil
	}}
}

// decodeToolInput strictly decodes one tool input object into out. Empty or
// absent input is {} (the zero value) only when the schema requires nothing;
// null, non-objects, unknown members, missing required members at any level
// and nulls the schema does not allow are errors so a model typo never runs
// the tool on zero values. The schema's own rules are checked once by
// jsonshape; unknown members are then left to json.Unmarshal's
// RejectUnknownMembers, which works at every level.
func decodeToolInput(raw jsontext.Value, shape *jsonshape.Shape, out any) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		raw = jsontext.Value("{}")
	}
	if !raw.IsValid() {
		return errors.New("invalid input: not valid JSON")
	}
	switch raw.Kind() {
	case jsontext.KindBeginObject:
	case jsontext.KindNull:
		return errors.New("invalid input: null is not a JSON object")
	default:
		return fmt.Errorf("invalid input: expected a JSON object, got %s", raw.Kind())
	}
	if err := shape.Check(raw, "input"); err != nil {
		return fmt.Errorf("invalid input: %w", err)
	}
	if err := json.Unmarshal(raw, out, json.RejectUnknownMembers(true)); err != nil {
		return fmt.Errorf("invalid input: %w", err)
	}
	return nil
}

// Verdict is a Policy's answer.
type Verdict uint8

// The verdicts.
const (
	Deny Verdict = iota // the model sees Reason as an error result; zero denies
	Allow
	Defer // the call stays pending until State.Approve, Deny or Resolve; a later Run asks again
)

func (v Verdict) String() string {
	switch v {
	case Deny:
		return "deny"
	case Allow:
		return "allow"
	case Defer:
		return "defer"
	}
	return fmt.Sprintf("Verdict(%d)", uint8(v))
}

// Decision is the outcome of a Policy for one call. The zero Decision
// denies it: a Policy that allows a call must say Verdict: Allow, also
// when it only sets Input or Halt.
type Decision struct {
	Verdict Verdict
	Reason  string
	// Input, when non-nil, replaces the call input before the tool runs.
	// The rewrite applies after ToolStart was yielded with the call as the
	// model sent it: ToolStart.Call.Input stays the original, while the
	// tool, ToolDone.Call.Input and history (when the batch is applied to
	// State) see the rewritten input, like a Repair.
	Input jsontext.Value
	// Halt ends the run after this step, whatever the verdict: an allowed
	// call still runs, a deferred call stays pending, a denied call sees
	// Reason. Run reports it on StepDone.Halt.
	Halt bool
}

// Allowed returns the Decision that runs the call.
func Allowed() Decision { return Decision{Verdict: Allow} }

// Denied returns the Decision that refuses the call and tells the model
// why; an empty reason reads "permission denied".
func Denied(reason string) Decision { return Decision{Verdict: Deny, Reason: reason} }

// Deferred returns the Decision that leaves the call pending, for someone
// to answer later with State.Approve, State.Deny or State.Resolve.
func Deferred() Decision { return Decision{Verdict: Defer} }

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

// callKey holds the fantasy.ToolCall being run for CallFromContext.
type callKey struct{}

// CallFromContext returns the tool call being run: the call an agent
// dispatched (after Repair and any Policy rewrite), or the one passed to
// Tool.Run directly. Its ID and raw Input are available to a handler that
// needs more than its decoded input, such as an MCP proxy forwarding the
// original arguments. ok is false when ctx is not from a tool run.
func CallFromContext(ctx context.Context) (fantasy.ToolCall, bool) {
	c, ok := ctx.Value(callKey{}).(fantasy.ToolCall)
	return c, ok
}

func withCall(ctx context.Context, c fantasy.ToolCall) context.Context {
	return context.WithValue(ctx, callKey{}, c)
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
