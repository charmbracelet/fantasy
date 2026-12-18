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
//   - An error before any output is the first item, with a zero Event.
//   - Every EventPartStart is matched by an EventPartEnd carrying the
//     complete part, before EventFinish.
//   - EventFinish is the last event.
type Model interface {
	Stream(ctx context.Context, req *Request) iter.Seq2[Event, error]
}

// ModelFunc adapts a function to Model.
type ModelFunc func(ctx context.Context, req *Request) iter.Seq2[Event, error]

func (f ModelFunc) Stream(ctx context.Context, req *Request) iter.Seq2[Event, error] {
	return f(ctx, req)
}

// Middleware wraps a Model. A wrapper should be a type with an
// Unwrap() Model method returning the model it wraps, as errors use
// Unwrap() error, so Describe and other optional interfaces are found
// through it; a ModelFunc hides what it wraps.
type Middleware func(Model) Model

// Wrap applies mw to m; the first middleware is the outermost.
func Wrap(m Model, mw ...Middleware) Model {
	for _, w := range slices.Backward(mw) {
		m = w(m)
	}
	return m
}

// Response is a collected stream.
type Response struct {
	Message Message
	Finish  FinishReason
	Usage   Usage
	Info    ResponseInfo
}

// Text joins the text parts of the response.
func (r *Response) Text() string { return r.Message.Text() }

// ErrNoFinish means a stream ended without EventFinish.
var ErrNoFinish = errors.New("fantasy: stream ended before finish")

// Accumulator builds a Response from stream events. Parts are placed by
// Index, not by the order they end in.
type Accumulator struct {
	resp     Response
	index    []int // index[i] is the stream Index of resp.Message.Parts[i]
	finished bool
}

// Add folds ev into the response.
func (a *Accumulator) Add(ev Event) {
	switch ev.Kind {
	case EventStart:
		if ev.Info != nil {
			a.resp.Info = *ev.Info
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
		if ev.Info != nil && ev.Info.Trailer != nil {
			a.resp.Info.Trailer = ev.Info.Trailer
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

// Text asks m for a reply to req and returns its text.
func Text(ctx context.Context, m Model, req *Request) (string, error) {
	r, err := Generate(ctx, m, req)
	if err != nil {
		return "", err
	}
	return r.Text(), nil
}
