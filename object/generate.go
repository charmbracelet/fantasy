package object

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonshape"
	"charm.land/fantasy/v2/schema"
)

// Generate asks m for an object of type T and decodes it strictly. The
// schema is Call.Schema, or derived from T when that is empty. See the
// package comment for modes, repair and retries.
//
// The error is always a *Error (errors.Is(err, ErrNoObject)), except for
// a Call that cannot be sent at all: a type T with no schema, a schema
// this package cannot read, an unknown Mode, a Name that is not a valid
// tool name, a Request that already has a tool of that name or a
// ToolChoice, or ModeTool with a schema whose root is not an object. Those
// are *fantasy.Error of kind ErrInvalidRequest, and nothing is sent. A nil
// error means a decoded object: never a zero T standing in for a failure.
func Generate[T any](ctx context.Context, m fantasy.Model, c Call) (*Result[T], error) {
	t, err := prepare[T](m, c)
	if err != nil {
		return nil, err
	}
	out, err := t.d.run(ctx)
	if err != nil {
		return nil, err
	}
	return t.result(out), nil
}

// GenerateValue is Generate for a runtime schema: the object stays
// JSON. Call.Schema is required, and the reply is validated against it
// (types, required members, unknown members of closed objects, nulls)
// before Validate runs. It never reflects on a Go type, so a program that
// only uses GenerateValue does not link that machinery.
func GenerateValue(ctx context.Context, m fantasy.Model, c Call) (*Result[jsontext.Value], error) {
	if len(c.Schema) == 0 {
		return nil, invalid("schema", errors.New("Call.Schema is required"))
	}
	d, err := newDriver(m, c)
	if err != nil {
		return nil, err
	}
	var obj jsontext.Value
	d.check = func(v jsontext.Value) error { obj = slices.Clone(v); return nil }
	out, err := d.run(ctx)
	if err != nil {
		return nil, err
	}
	return &Result[jsontext.Value]{Object: obj, Raw: out.raw, Usage: out.usage, Finish: out.finish, Info: out.info, Attempts: out.attempts, Repaired: out.repaired}, nil
}

func invalid(param string, err error) error {
	return &fantasy.Error{Kind: fantasy.ErrInvalidRequest, Param: param, Message: err.Error(), Cause: err}
}

// typed is a driver whose accepted reply decodes into T.
type typed[T any] struct {
	d   *driver
	obj T
}

// prepare reads the schema (deriving it from T when the call has none) and
// builds the driver.
func prepare[T any](m fantasy.Model, c Call) (*typed[T], error) {
	if len(c.Schema) == 0 {
		s, err := schema.Generate(reflect.TypeFor[T]())
		if err != nil {
			return nil, invalid("schema", err)
		}
		c.Schema = s
	}
	d, err := newDriver(m, c)
	if err != nil {
		return nil, err
	}
	t := &typed[T]{d: d}
	d.check = func(v jsontext.Value) error {
		var obj T
		if err := decode(v, &obj); err != nil {
			return err
		}
		t.obj = obj
		return nil
	}
	// t.obj holds the reply being checked by the time Validate runs.
	validate := d.c.Validate
	d.c.Validate = func(v jsontext.Value) error {
		// A method of T, on its value or its pointer, is on &t.obj; a
		// pointer or interface T has it on the value only.
		x, ok := any(&t.obj).(validator)
		if !ok {
			x = valueValidator(t.obj)
		}
		if x != nil {
			if err := x.Validate(); err != nil {
				return err
			}
		}
		if validate == nil {
			return nil
		}
		return validate(v)
	}
	return t, nil
}

// validator is an object that checks itself.
type validator interface{ Validate() error }

// valueValidator is obj as a validator, or nil when it has no Validate
// method or is the nil pointer of a null reply, which has nothing to check.
func valueValidator(obj any) validator {
	x, ok := obj.(validator)
	if !ok {
		return nil
	}
	if v := reflect.ValueOf(obj); v.Kind() == reflect.Pointer && v.IsNil() {
		return nil
	}
	return x
}

func (t *typed[T]) result(out outcome) *Result[T] {
	return &Result[T]{Object: t.obj, Raw: out.raw, Usage: out.usage, Finish: out.finish, Info: out.info, Attempts: out.attempts, Repaired: out.repaired}
}

// decode strictly decodes one JSON value into out: members the target
// does not have are errors, as in the agent's tool inputs.
func decode(v jsontext.Value, out any) error {
	if err := json.Unmarshal(v, out, json.RejectUnknownMembers(true)); err != nil {
		return fmt.Errorf("decode: %w", err)
	}
	return nil
}

// driver runs the attempts of one call. Generate and Stream share it;
// Stream sets the hooks.
type driver struct {
	m     fantasy.Model
	c     Call
	name  string
	shape *jsonshape.Shape
	// tool says the schema can be a tool's input, which needs an object root.
	tool bool
	// check decodes a reply that passed the schema checks into the typed
	// result.
	check func(jsontext.Value) error

	// begin, when set, is called as each attempt starts, with its mode.
	begin func(Mode)
	// event, when set, sees every event of every attempt; false stops the
	// call (the consumer is gone). fault sees an error that ends a
	// model stream.
	event func(fantasy.Event) bool
	fault func(error)
}

type outcome struct {
	raw      jsontext.Value
	usage    fantasy.Usage
	finish   fantasy.FinishReason
	info     fantasy.ResponseInfo
	attempts int
	repaired bool
}

// maxNameLen is the longest tool name the APIs take.
const maxNameLen = 64

func newDriver(m fantasy.Model, c Call) (*driver, error) {
	sh, err := jsonshape.Parse(c.Schema)
	if err != nil {
		return nil, invalid("schema", err)
	}
	d := &driver{m: m, c: c, name: c.Name, shape: sh, tool: sh.Kinds == jsonshape.KindObject}
	if d.name == "" {
		d.name = "object"
	}
	return d, d.checkCall()
}

// checkCall rejects calls whose request would not mean what the caller
// wrote, before anything is sent.
func (d *driver) checkCall() error {
	bad := func(param, format string, args ...any) error {
		return invalid(param, fmt.Errorf(format, args...))
	}
	if d.c.Mode > ModeText {
		return bad("mode", "Call.Mode %d is not a mode", d.c.Mode)
	}
	if len(d.name) > maxNameLen {
		return bad("name", "Call.Name is longer than %d characters", maxNameLen)
	}
	for i := range len(d.name) {
		if ch := d.name[i]; !('a' <= ch && ch <= 'z' || 'A' <= ch && ch <= 'Z' || '0' <= ch && ch <= '9' || ch == '_' || ch == '-') {
			return bad("name", "Call.Name %q has a character outside letters, digits, _ and -", d.name)
		}
	}
	usesTool := d.c.Mode == ModeTool || d.c.Mode == ModeAuto && d.tool
	if d.c.Mode == ModeTool && !d.tool {
		have := "has no type"
		if d.shape.Kinds != 0 {
			have = "is " + d.shape.Kinds.String()
		}
		return bad("schema", "ModeTool needs a schema whose root is an object (type \"object\"), but the root %s; use ModeNative or ModeText", have)
	}
	if usesTool {
		for _, t := range d.c.Request.Tools {
			if t.Name == d.name {
				return bad("tools", "Call.Request already has a tool named %q; set Call.Name to another name", d.name)
			}
		}
		if d.c.Request.ToolChoice != (fantasy.ToolChoice{}) {
			return bad("tool_choice", "Call.Request.ToolChoice is set, but ModeTool and ModeAuto force the object tool with their own ToolChoice; clear it")
		}
	}
	return nil
}

// stopped ends a call whose consumer stopped listening. It matches
// context.Canceled.
type stopped struct{}

func (stopped) Error() string { return "object: stream closed before the call finished" }
func (stopped) Unwrap() error { return context.Canceled }

// repairFor returns the repair that applies to mode: the call's own, or
// the mode's default; nil means replies are taken exactly as sent.
func (d *driver) repairFor(mode Mode) RepairFunc {
	if d.c.DisableRepair {
		return nil
	}
	if d.c.Repair != nil {
		return d.c.Repair
	}
	if mode != ModeNative {
		return JSONRepair
	}
	return nil
}

// run makes the attempts. Its error is a *Error carrying what the
// attempts cost.
func (d *driver) run(ctx context.Context) (out outcome, err error) {
	mode, auto := d.c.Mode, d.c.Mode == ModeAuto
	if auto {
		mode = ModeNative
	}
	failures := 0
	var raw jsontext.Value
	repaired := false
	fail := func(cause error) (outcome, error) {
		return out, &Error{Raw: raw, Cause: cause, Usage: out.usage, Finish: out.finish, Attempts: out.attempts, Repaired: repaired}
	}
	for {
		if err := ctx.Err(); err != nil {
			return fail(err)
		}
		if d.begin != nil {
			d.begin(mode)
		}
		out.attempts++
		resp, err := d.call(ctx, d.request(mode))
		out.usage = out.usage.Add(resp.Usage)
		out.finish, out.info = resp.Finish, resp.Info
		raw, repaired = nil, false
		if err != nil {
			return fail(err)
		}
		var called bool
		raw, called = d.reply(resp, mode)
		if resp.Finish == fantasy.FinishContentFilter {
			msg := "reply blocked by the content filter"
			if m := resp.Info.FinishMessage; m != "" {
				msg += ": " + m
			}
			return fail(&fantasy.Error{Kind: fantasy.ErrContentFilter, API: fantasy.Describe(d.m).API, Message: msg})
		}
		if resp.Finish == fantasy.FinishLength {
			// Cut off by the limit: the same request would be cut off
			// again, so no repair and no retry. What arrived whole counts.
			if !called {
				return fail(ErrTruncated)
			}
			v, kind, err := d.accept(raw)
			switch {
			case err == nil && jsonshape.KindOf(v[0]) != jsonshape.KindNumber:
				// A number is valid before it is complete (12 may be 123);
				// every other root ends with a byte that proves it whole.
				out.raw = v
				return out, nil
			case err == nil || kind == failParse:
				return fail(ErrTruncated)
			}
			return fail(err)
		}
		var cause error
		var kind failKind
		if called {
			var v jsontext.Value
			v, repaired, kind, cause = d.verify(ctx, raw, mode)
			if cause == nil {
				out.raw, out.repaired = v, repaired
				return out, nil
			}
		} else {
			cause = fmt.Errorf("the model did not call the %q tool", d.name)
		}
		if auto && mode == ModeNative && d.tool && kind == failParse {
			// The reply is not one JSON value: the provider ignored the
			// output format. Ask again with a tool, once, outside the budget.
			mode, auto = ModeTool, false
			continue
		}
		if failures++; failures > d.c.Retries {
			return fail(cause)
		}
		d.feedback(resp.Message, cause)
	}
}

// feedback adds a rejected reply and why it was rejected to the messages
// of the next attempts, so the model corrects it instead of guessing
// again. Every tool call in the reply gets an error result, as the APIs
// require; a reply without one is answered by the user.
func (d *driver) feedback(reply fantasy.Message, cause error) {
	why := []fantasy.Part{{Kind: fantasy.PartText, Text: "Rejected: " + cause.Error() + ". Send the complete corrected JSON."}}
	answer := fantasy.Message{Role: fantasy.RoleUser, Parts: why}
	said := false // the reply has more to show than reasoning
	for i := range reply.Parts {
		switch p := &reply.Parts[i]; {
		case p.ToolCall != nil:
			if answer.Role == fantasy.RoleUser {
				answer = fantasy.Message{Role: fantasy.RoleTool}
			}
			said = true
			answer.Parts = append(answer.Parts, fantasy.Part{Kind: fantasy.PartToolResult, ToolResult: &fantasy.ToolResult{CallID: p.ToolCall.ID, Name: p.ToolCall.Name, Parts: why, IsError: true}})
		case strings.TrimSpace(p.Text) != "":
			said = true
		}
	}
	msgs := slices.Clip(d.c.Request.Messages) // the caller's array is never written
	if said {
		msgs = append(msgs, reply) // the APIs refuse an assistant message without content
	}
	d.c.Request.Messages = append(msgs, answer)
}

// call sends req and collects the reply, showing each event to the hook.
// The response holds what arrived, whatever the error.
func (d *driver) call(ctx context.Context, req *fantasy.Request) (*fantasy.Response, error) {
	var acc fantasy.Accumulator
	// banked is the usage of responses a later EventStart replaced.
	var banked fantasy.Usage
	started := false
	response := func() *fantasy.Response {
		resp := acc.Response()
		resp.Usage = banked.Add(resp.Usage)
		return resp
	}
	for ev, err := range d.m.Stream(ctx, req) {
		if err != nil {
			if d.fault != nil {
				d.fault(err)
			}
			return response(), err
		}
		if ev.Kind == fantasy.EventStart {
			if started {
				banked = response().Usage
			}
			started = true
		}
		acc.Add(ev)
		if d.event != nil && !d.event(ev) {
			return response(), stopped{}
		}
	}
	if !acc.Finished() {
		return response(), fantasy.ErrNoFinish
	}
	return response(), nil
}

// request builds the request of one attempt: a clone of the template,
// changed for mode.
func (d *driver) request(mode Mode) *fantasy.Request {
	req := d.c.Request.Clone()
	req.Output = nil
	switch mode {
	case ModeNative:
		req.Output = &fantasy.OutputSchema{Name: d.name, Schema: slices.Clone(d.c.Schema)}
	case ModeTool:
		req.Tools = append(req.Tools, fantasy.ToolSpec{
			Name:        d.name,
			Description: "Return the result as the input of this tool, matching its schema.",
			Schema:      slices.Clone(d.c.Schema),
		})
		req.ToolChoice = fantasy.ToolChoice{Mode: fantasy.ToolNamed, Name: d.name}
	case ModeText:
		req.System = append(req.System, fantasy.TextPart(
			"Respond with one JSON value that matches this JSON Schema, and nothing else: no prose, no code fence.\n"+string(d.c.Schema)))
	}
	return req
}

// reply extracts the model's answer from resp: the text, or the named
// tool call's input. called is false only in tool mode, when the call was
// not made.
func (d *driver) reply(resp *fantasy.Response, mode Mode) (raw jsontext.Value, called bool) {
	if mode != ModeTool {
		return jsontext.Value(resp.Text()), true
	}
	for _, p := range resp.Message.Parts {
		if p.Kind != fantasy.PartToolCall || p.ToolCall.Name != d.name {
			continue
		}
		return jsontext.Value(p.ToolCall.RawInput()), true
	}
	return nil, false
}

// failKind says what kind of check a reply failed: Repair applies to the
// first two, which are about the reply's form (see [Call.Repair]).
type failKind uint8

const (
	failContent failKind = iota // schema or Validate
	failParse                   // not one JSON value of the root's kind
	failDecode                  // valid JSON that the Go type refuses
)

// verify accepts raw or says why not, trying Repair once when the reply's
// form is wrong. repaired says the accepted value is Repair's output (or,
// with err, that a repair was tried and the failure is the repaired
// reply's).
func (d *driver) verify(ctx context.Context, raw jsontext.Value, mode Mode) (v jsontext.Value, repaired bool, kind failKind, err error) {
	v, kind, err = d.accept(raw)
	if err == nil || kind == failContent {
		return v, false, kind, err
	}
	if repair := d.repairFor(mode); repair != nil {
		// A Repair that hands the reply back has repaired nothing.
		if fixed, ok := repair(ctx, slices.Clone(raw), err); ok && !bytes.Equal(fixed, raw) {
			v2, kind2, err2 := d.accept(fixed)
			if err2 == nil {
				return v2, true, failContent, nil
			}
			return nil, true, kind2, fmt.Errorf("after repair: %w", err2)
		}
	}
	return nil, false, kind, err
}

// errNotJSON is the cause of a reply that is not one JSON value.
var errNotJSON = errors.New("reply is not one valid JSON value")

// accept checks one candidate: JSON of the root's kind, schema, strict
// decode, Validate. It returns the JSON value, without the whitespace
// around it, and what kind of check failed.
func (d *driver) accept(raw jsontext.Value) (jsontext.Value, failKind, error) {
	v := jsontext.Value(bytes.TrimSpace(raw))
	if len(v) == 0 {
		return nil, failParse, errors.New("the reply is empty")
	}
	if !v.IsValid() {
		c := slices.Clone(v)
		if err := c.Compact(); err != nil {
			return nil, failParse, fmt.Errorf("%w: %w", errNotJSON, err)
		}
		return nil, failParse, errNotJSON
	}
	if k := jsonshape.KindOf(v[0]); (k == jsonshape.KindNull && !d.shape.Nullable) || (k != jsonshape.KindNull && !d.shape.Kinds.Accepts(k)) {
		return nil, failParse, fmt.Errorf("the reply is %s, the schema wants %s", k, d.shape.Kinds)
	}
	if err := d.shape.Check(v, "the object"); err != nil {
		return nil, failContent, err
	}
	if err := d.check(v); err != nil {
		return nil, failDecode, err
	}
	if d.c.Validate != nil {
		if err := d.c.Validate(slices.Clone(v)); err != nil {
			return nil, failContent, fmt.Errorf("validate: %w", err)
		}
	}
	return slices.Clone(v), failContent, nil
}
