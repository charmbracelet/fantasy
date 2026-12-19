package object

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"reflect"
	"slices"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/schema"
)

// Generate asks m for an object of type T and decodes it strictly. The
// schema is Call.Schema, or derived from T when that is empty. See the
// package comment for modes, repair and retries.
//
// The error is always a *Error (errors.Is(err, ErrNoObject)), except for
// a Call that cannot be sent at all: a type T with no schema, or a
// schema this package cannot read, is a *fantasy.Error of kind
// ErrInvalidRequest. A nil error means a decoded object: never a zero T
// standing in for a failure.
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
	return t, nil
}

func (t *typed[T]) result(out outcome) *Result[T] {
	return &Result[T]{Object: t.obj, Raw: out.raw, Usage: out.usage, Finish: out.finish, Info: out.info, Attempts: out.attempts}
}

// GenerateValue is Generate for a runtime schema: the object stays
// JSON. Call.Schema is required, and the reply is validated against it
// (types, required members, unknown members of closed objects, nulls)
// before Validate runs.
func GenerateValue(ctx context.Context, m fantasy.Model, c Call) (*Result[jsontext.Value], error) {
	if len(c.Schema) == 0 {
		return nil, invalid("schema", errors.New("Call.Schema is required"))
	}
	return Generate[jsontext.Value](ctx, m, c)
}

func invalid(param string, err error) error {
	return &fantasy.Error{Kind: fantasy.ErrInvalidRequest, Param: param, Message: err.Error(), Cause: err}
}

// driver runs the attempts of one call. Generate and Stream share it;
// Stream sets the hooks.
type driver struct {
	m     fantasy.Model
	c     Call
	name  string
	shape *shape
	open  byte // the byte that starts a reply's JSON: '{', or '[' for an array schema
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
}

func newDriver(m fantasy.Model, c Call) (*driver, error) {
	sh, err := parseShape(c.Schema)
	if err != nil {
		return nil, invalid("schema", err)
	}
	d := &driver{m: m, c: c, name: c.Name, shape: sh, open: '{'}
	if d.name == "" {
		d.name = "object"
	}
	if sh.kinds == kArray {
		d.open = '['
	}
	return d, nil
}

// errStopped ends a call whose consumer stopped listening.
var errStopped = errors.New("object: stream consumer stopped")

// run makes the attempts. Its error is a *Error carrying what the
// attempts cost.
func (d *driver) run(ctx context.Context) (out outcome, err error) {
	mode, auto := d.c.Mode, d.c.Mode == ModeAuto
	if auto {
		mode = ModeNative
	}
	budget := max(d.c.Attempts, 1)
	failures := 0
	var raw jsontext.Value
	fail := func(cause error) (outcome, error) {
		return out, &Error{Raw: raw, Cause: cause, Usage: out.usage, Finish: out.finish, Attempts: out.attempts}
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
		raw = nil
		if err != nil {
			return fail(err)
		}
		switch resp.Finish {
		case fantasy.FinishLength:
			raw, _ = d.reply(resp, mode)
			return fail(ErrTruncated)
		case fantasy.FinishContentFilter:
			raw, _ = d.reply(resp, mode)
			return fail(reason("object: reply blocked by the content filter"))
		}
		var found bool
		raw, found = d.reply(resp, mode)
		if !found && auto && mode == ModeNative {
			// The provider answered without an object and without an
			// error: it ignored the output format. Ask with a tool.
			mode, auto = ModeTool, false
			continue
		}
		v, cause := d.verify(ctx, raw, found, mode)
		if cause == nil {
			out.raw = v
			return out, nil
		}
		if failures++; failures >= budget {
			return fail(cause)
		}
	}
}

// call sends req and collects the reply, showing each event to the hook.
// The response holds what arrived, whatever the error.
func (d *driver) call(ctx context.Context, req *fantasy.Request) (*fantasy.Response, error) {
	var acc fantasy.Accumulator
	for ev, err := range d.m.Stream(ctx, req) {
		if err != nil {
			if d.fault != nil {
				d.fault(err)
			}
			return acc.Response(), err
		}
		acc.Add(ev)
		if d.event != nil && !d.event(ev) {
			return acc.Response(), errStopped
		}
	}
	if !acc.Finished() {
		return acc.Response(), fantasy.ErrNoFinish
	}
	return acc.Response(), nil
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
// tool call's input. found says whether there is an object to check at
// all: for text, whether it holds an opening bracket; for a tool, whether
// the call was made. A reply without one is not malformed, it is missing.
func (d *driver) reply(resp *fantasy.Response, mode Mode) (raw jsontext.Value, found bool) {
	if mode != ModeTool {
		raw = jsontext.Value(resp.Text())
		return raw, bytes.IndexByte(raw, d.open) >= 0
	}
	for _, p := range resp.Message.Parts {
		if p.Kind != fantasy.PartToolCall || p.ToolCall.Name != d.name {
			continue
		}
		in := p.ToolCall.Input
		if p.ToolCall.Invalid {
			// A call cut off or not JSON keeps its raw text as a JSON string.
			if s, err := jsontext.AppendUnquote(nil, in); err == nil {
				return jsontext.Value(s), true
			}
		}
		return slices.Clone(in), true
	}
	return nil, false
}

// verify accepts raw or says why not, repairing it once when it fails.
func (d *driver) verify(ctx context.Context, raw jsontext.Value, found bool, mode Mode) (jsontext.Value, error) {
	if !found {
		if mode == ModeTool {
			return nil, fmt.Errorf("the model did not call the %q tool", d.name)
		}
		return nil, errors.New("the reply holds no JSON object")
	}
	v, err := d.accept(raw)
	if err == nil {
		return v, nil
	}
	repair := d.c.Repair
	if repair == nil && mode != ModeNative {
		repair = JSONRepair
	}
	if repair != nil {
		if fixed, ok := repair(ctx, slices.Clone(raw), err); ok {
			v2, err2 := d.accept(fixed)
			if err2 == nil {
				return v2, nil
			}
			return nil, fmt.Errorf("after repair: %w", err2)
		}
	}
	return nil, err
}

// accept checks one candidate: JSON, schema, strict decode, Validate. It
// returns the JSON value, without the whitespace around it.
func (d *driver) accept(raw jsontext.Value) (jsontext.Value, error) {
	v := jsontext.Value(bytes.TrimSpace(raw))
	if len(v) == 0 {
		return nil, errors.New("the reply is empty")
	}
	if !v.IsValid() {
		c := slices.Clone(v)
		if err := c.Compact(); err != nil {
			return nil, fmt.Errorf("%w: %w", errNotJSON, err)
		}
		return nil, errNotJSON
	}
	if err := d.shape.check(v); err != nil {
		return nil, err
	}
	if err := d.check(v); err != nil {
		return nil, err
	}
	if d.c.Validate != nil {
		if err := d.c.Validate(slices.Clone(v)); err != nil {
			return nil, fmt.Errorf("validate: %w", err)
		}
	}
	return slices.Clone(v), nil
}
