package fantasy

import (
	"context"
	"errors"
	"iter"
	"slices"
)

// Model is anything that can answer a Request with a stream of events.
//
// The stream follows these rules, which fantasytest checks:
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

// Middleware wraps a Model.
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

// Collect drains a stream into a Response. On error it returns the parts
// completed so far along with the error.
func Collect(stream iter.Seq2[Event, error]) (*Response, error) {
	r := &Response{Message: Message{Role: RoleAssistant}}
	finished := false
	for ev, err := range stream {
		if err != nil {
			return r, err
		}
		switch ev.Kind {
		case EventStart:
			if ev.Info != nil {
				r.Info = *ev.Info
			}
		case EventPartEnd:
			r.Message.Parts = append(r.Message.Parts, *ev.Part)
		case EventUsage:
			r.Usage = r.Usage.Merge(*ev.Usage)
		case EventFinish:
			r.Finish = ev.Finish
			if ev.Info != nil && ev.Info.Trailer != nil {
				r.Info.Trailer = ev.Info.Trailer
			}
			finished = true
		}
	}
	if !finished {
		return r, ErrNoFinish
	}
	return r, nil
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
