package fantasy

import (
	"context"
	"errors"
	"iter"
	"slices"
)

// Model is anything that can answer a Request with a stream of events.
//
// The stream follows these rules; fantasytest.CheckStream lists the full
// contract and checks it:
//   - EventStart comes first, once, with Info set.
//   - Parts have dense indexes: the first part is 0 and each new
//     EventPartStart takes the next one.
//   - Every EventPartStart is matched by exactly one EventPartEnd carrying
//     the complete part; deltas for a part come only between the two.
//   - EventFinish comes last, once, after every part has ended, with
//     Finish set: FinishUnknown for a reason fantasy has no name for.
//   - An error ends the stream: no EventFinish follows it. An error before
//     any output is the first item, with a zero Event.
//   - EventKeepalive may come anywhere before the end and carries nothing.
//   - A tool call cut off by the token limit ends Invalid, its partial
//     input kept as a JSON string.
//   - The stream must stop as soon as yield returns false. A model that
//     keeps yielding after that breaks range-over-func and the caller's
//     break: the caller has stopped reading, and may be gone.
//
// Model never grows: new capabilities arrive as optional interfaces,
// found by a type assertion on the model or on what its Unwrap() Model
// chain returns, as Describe does.
type Model interface {
	Stream(ctx context.Context, req *Request) iter.Seq2[Event, error]
}

// ModelFunc adapts a function to Model.
type ModelFunc func(ctx context.Context, req *Request) iter.Seq2[Event, error]

// Stream calls f.
func (f ModelFunc) Stream(ctx context.Context, req *Request) iter.Seq2[Event, error] {
	return f(ctx, req)
}

// DynamicModel returns a Model that calls resolve on every Stream call to
// choose the model to send to. The choice can change between calls, and
// between retry attempts of a WithRetry wrapper, which calls Stream again
// for each attempt. If resolve returns an error, the stream yields it; a
// nil Model with no error is an error too. Describe returns the zero
// Description, since the model is not known until resolve runs.
func DynamicModel(resolve func(ctx context.Context) (Model, error)) Model {
	return dynamicModel(resolve)
}

type dynamicModel func(ctx context.Context) (Model, error)

func (f dynamicModel) Stream(ctx context.Context, req *Request) iter.Seq2[Event, error] {
	m, err := f(ctx)
	if err == nil && m == nil {
		err = errors.New("fantasy: DynamicModel resolved a nil Model")
	}
	if err != nil {
		return func(yield func(Event, error) bool) {
			yield(Event{}, err)
		}
	}
	return m.Stream(ctx, req)
}

// Middleware wraps a Model. A wrapper should be a type with an
// Unwrap() Model method returning the model it wraps, as errors use
// Unwrap() error, so Describe and other optional interfaces are found
// through it; a ModelFunc hides what it wraps.
type Middleware func(Model) Model

// Wrap applies mw to m in the order given; the first middleware is the
// outermost.
//
// An idle timeout must sit inside retries to be retried: set
// RetryPolicy.IdleTimeout, or list WithRetry before WithIdleTimeout. The
// other way round one timer spans all attempts and their waits, and ends
// the whole call.
func Wrap(m Model, mw ...Middleware) Model {
	for _, w := range slices.Backward(mw) {
		m = w(m)
	}
	return m
}

// Rewrite returns middleware that sends the model what fn makes of each
// request. fn gets a shallow copy: it may set the copy's fields and return
// it, or return another request, but what the fields point to still belongs
// to the caller, so replace a slice, map or pointer rather than editing it
// in place, or edit a Request.Clone. An error from fn is yielded and
// nothing is sent; so is a nil request. A nil request from the caller is an
// ErrInvalidRequest Error, and fn is not called.
//
// The wrapper has an Unwrap method, so Describe and NewEncodeCache see the
// model below. Wrapping a nil Model gives nil, so Fallback ignores it.
func Rewrite(fn func(context.Context, *Request) (*Request, error)) Middleware {
	return func(m Model) Model {
		if m == nil {
			return nil
		}
		return &rewriteModel{next: m, fn: fn}
	}
}

type rewriteModel struct {
	next Model
	fn   func(context.Context, *Request) (*Request, error)
}

func (m *rewriteModel) Unwrap() Model { return m.next }

func (m *rewriteModel) Stream(ctx context.Context, req *Request) iter.Seq2[Event, error] {
	return func(yield func(Event, error) bool) {
		if req == nil {
			yield(Event{}, &Error{Kind: ErrInvalidRequest, API: Describe(m.next).API, Message: "nil Request"})
			return
		}
		r := *req
		out, err := m.fn(ctx, &r)
		if err == nil && out == nil {
			err = errors.New("fantasy: Rewrite function returned a nil Request")
		}
		if err != nil {
			yield(Event{}, err)
			return
		}
		m.next.Stream(ctx, out)(yield)
	}
}

// At binds m to a model name: every request goes out with Request.Model
// set to model, whatever the caller put there. It lets models that need
// different names share one request, as under Fallback. At of a nil Model is
// nil.
func At(m Model, model string) Model {
	return Rewrite(func(_ context.Context, r *Request) (*Request, error) {
		r.Model = model
		return r, nil
	})(m)
}

// Response is a collected stream. It reports one call; it is not a
// storage format and may gain fields. Persist Response.Message (or an
// agent.State), which round-trips through JSON.
type Response struct {
	Message Message
	Finish  FinishReason
	Usage   Usage
	Info    ResponseInfo
}

// Text joins the text parts of the response.
func (r *Response) Text() string { return r.Message.Text() }

// ToolCalls returns the tool calls of the response, in order.
func (r *Response) ToolCalls() []ToolCall { return r.Message.ToolCalls() }

// ErrNoFinish means a stream ended without EventFinish.
var ErrNoFinish = errors.New("fantasy: stream ended before finish")

// Accumulator builds a Response from stream events. Parts are placed by
// Index, not by the order they end in.
type Accumulator struct {
	resp     Response
	index    []int // index[i] is the stream Index of resp.Message.Parts[i]
	started  bool
	finished bool
}

// Add folds ev into the response. A second EventStart means the model
// below restarted the response (a retry after output), so everything
// collected so far is dropped, usage included, and the response starts
// over. EventKeepalive and unknown kinds are ignored.
func (a *Accumulator) Add(ev Event) {
	switch ev.Kind {
	case EventStart:
		if a.started {
			// Parts are not reused: an earlier Response may share them.
			*a = Accumulator{index: a.index[:0]}
		}
		a.started = true
		if ev.Info != nil {
			a.resp.Info = *ev.Info
			a.resp.Info.Extra = cloneValues(ev.Info.Extra)
		}
	case EventPartEnd:
		if ev.Part == nil {
			return
		}
		// Insertion from the back: in-order streams cost O(1) per part.
		parts := append(a.resp.Message.Parts, Part{})
		a.index = append(a.index, 0)
		i := len(parts) - 1
		for ; i > 0 && a.index[i-1] > ev.Index; i-- {
			parts[i], a.index[i] = parts[i-1], a.index[i-1]
		}
		parts[i], a.index[i] = *ev.Part, ev.Index
		a.resp.Message.Parts = parts
	case EventUsage:
		if ev.Usage != nil {
			a.resp.Usage = a.resp.Usage.Merge(*ev.Usage)
		}
	case EventFinish:
		a.resp.Finish = ev.Finish
		if ev.Info != nil {
			if ev.Info.Trailer != nil {
				a.resp.Info.Trailer = ev.Info.Trailer
			}
			a.resp.Info.FinishRaw = ev.Info.FinishRaw
			a.resp.Info.FinishMessage = ev.Info.FinishMessage
			if len(ev.Info.Extra) > 0 {
				if a.resp.Info.Extra == nil {
					a.resp.Info.Extra = cloneValues(ev.Info.Extra)
				} else {
					for k, v := range ev.Info.Extra {
						a.resp.Info.Extra[k] = slices.Clone(v)
					}
				}
			}
		}
		a.finished = true
	}
}

// Finished reports whether EventFinish was seen.
func (a *Accumulator) Finished() bool { return a.finished }

// Response returns the response so far: the parts that ended, in Index
// order. It shares memory with the accumulator.
func (a *Accumulator) Response() *Response {
	r := a.resp
	r.Message.Role = RoleAssistant
	return &r
}

// Collect drains a stream into a Response. On error it returns the parts
// completed so far along with the error.
func Collect(stream iter.Seq2[Event, error]) (*Response, error) {
	var a Accumulator
	for ev, err := range stream {
		if err != nil {
			return a.Response(), err
		}
		a.Add(ev)
	}
	if !a.Finished() {
		return a.Response(), ErrNoFinish
	}
	return a.Response(), nil
}

// Generate streams req from m and collects the result.
func Generate(ctx context.Context, m Model, req *Request) (*Response, error) {
	return Collect(m.Stream(ctx, req))
}

// ErrTruncated means Text got a reply cut off by the token limit
// (FinishLength).
var ErrTruncated = errors.New("fantasy: reply cut off by the token limit")

// Text asks m for a reply to req and returns its text. A nil error means
// the text is all the model had to say: a reply cut off by the token limit
// fails with ErrTruncated and one the provider blocked with an Error of
// Kind ErrContentFilter. Both still return the text that arrived; any
// other error returns "". Use Generate to accept such replies.
func Text(ctx context.Context, m Model, req *Request) (string, error) {
	r, err := Generate(ctx, m, req)
	if err != nil {
		return "", err
	}
	switch r.Finish {
	case FinishLength:
		err = ErrTruncated
	case FinishContentFilter:
		err = &Error{Kind: ErrContentFilter, API: Describe(m).API, Message: r.Info.FinishMessage}
	}
	return r.Text(), err
}
