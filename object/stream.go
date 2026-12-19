package object

import (
	"context"
	"errors"
	"iter"
	"strings"

	"charm.land/fantasy/v2"
)

// StreamResult is a call in progress. Nothing is sent until the first of
// Partial, Events or Result is used. It is for one goroutine.
//
// The three methods read one underlying stream: an item goes to whichever
// call pulled it, so drive it with one of Partial and Events, then call
// Result, which drains whatever is left and reports the outcome. A
// consumer that stops early and does not call Result should call Close.
type StreamResult[T any] struct {
	ctx context.Context
	m   fantasy.Model
	c   Call

	started bool
	done    bool
	next    func() (item, bool)
	stop    func()
	res     *Result[T]
	err     error
}

// item is what one pull delivers: an event, or an error that ended the
// model's stream, and the closed partial document when it changed.
type item struct {
	ev      fantasy.Event
	srcErr  error  // the model's stream failed
	foldErr error  // the reply cannot be folded into an object
	doc     []byte // the closed document, valid until the next pull
	changed bool
}

// Stream is Generate with progress: it sends the call and folds the
// reply's deltas (text in native and text mode, the object tool's input
// in tool mode) into partial objects as they arrive.
func Stream[T any](ctx context.Context, m fantasy.Model, c Call) *StreamResult[T] {
	return &StreamResult[T]{ctx: ctx, m: m, c: c}
}

// start launches the call as a coroutine the consumers pull from.
func (s *StreamResult[T]) start() {
	if s.started {
		return
	}
	s.started = true
	t, err := prepare[T](s.m, s.c)
	if err != nil {
		s.err, s.done = err, true
		return
	}
	d := t.d
	f := &fold{d: d, toolIdx: -1}
	var yield func(item) bool
	d.begin = f.begin
	d.event = func(ev fantasy.Event) bool { return yield(f.add(ev)) }
	d.fault = func(err error) { yield(item{srcErr: err}) }
	s.next, s.stop = iter.Pull(iter.Seq[item](func(y func(item) bool) {
		yield = y
		out, err := d.run(s.ctx)
		if err != nil {
			s.err = err
			return
		}
		s.res = t.result(out)
	}))
}

// pulled returns the next item; false means the call has ended.
func (s *StreamResult[T]) pulled() (item, bool) {
	s.start()
	if s.done {
		return item{}, false
	}
	it, ok := s.next()
	if !ok {
		s.done = true
		s.stop()
	}
	return it, ok
}

// Close ends a call the consumer abandoned. It is not needed after Result.
func (s *StreamResult[T]) Close() {
	if s.started && !s.done {
		s.done = true
		s.stop()
		if s.err == nil && s.res == nil {
			s.err = &Error{Cause: context.Canceled}
		}
	}
}

// Events yields the model's events as they come, for every attempt: text,
// reasoning, tool input deltas, usage. A retry or ModeAuto's fallback
// starts over with a new EventStart. An error that ends the model's
// stream is yielded as the last item; Result holds the whole outcome.
func (s *StreamResult[T]) Events() iter.Seq2[fantasy.Event, error] {
	return func(yield func(fantasy.Event, error) bool) {
		for {
			it, ok := s.pulled()
			if !ok {
				if s.err != nil && s.next == nil {
					yield(fantasy.Event{}, s.err)
				}
				return
			}
			if it.srcErr != nil {
				if !yield(fantasy.Event{}, it.srcErr) {
					return
				}
				continue
			}
			if !yield(it.ev, nil) {
				return
			}
		}
	}
}

// Partial yields the object as far as it is known, each time it grows:
// the first value is the empty object, then every complete member and
// element, never a half-written string or number. A value is yielded only
// when its JSON differs from the last one's. After a retry the partials
// start over.
//
// Failures are yielded as (zero, err), not dropped: a reply that cannot
// be folded into an object (invalid JSON, a member the schema forbids), a
// partial that does not decode into T, and an error that ends the
// model's stream. Partials are not checked for required members, which
// arrive late; Result is the authority on the final object.
func (s *StreamResult[T]) Partial() iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		var zero T
		last := ""
		for {
			it, ok := s.pulled()
			if !ok {
				if s.err != nil && s.next == nil {
					yield(zero, s.err)
				}
				return
			}
			switch {
			case it.srcErr != nil:
				if !yield(zero, it.srcErr) {
					return
				}
			case it.foldErr != nil:
				if !yield(zero, it.foldErr) {
					return
				}
			case it.changed:
				var t T
				if err := decode(it.doc, &t); err != nil {
					// The same failure on every later delta is told once.
					if msg := err.Error(); msg != last {
						last = msg
						if !yield(zero, err) {
							return
						}
					}
					continue
				}
				last = ""
				if !yield(t, nil) {
					return
				}
			}
		}
	}
}

// Result drains the call and returns its outcome: the decoded, checked
// object, or a *Error. It is never a nil Result with a nil error.
func (s *StreamResult[T]) Result() (*Result[T], error) {
	for {
		if _, ok := s.pulled(); !ok {
			break
		}
	}
	if s.res == nil && s.err == nil {
		s.err = &Error{Cause: errors.New("object: the call ended without a result")}
	}
	if s.err != nil {
		return nil, s.err
	}
	return s.res, nil
}

// fold turns the events of the attempts into closed partial documents.
type fold struct {
	d       *driver
	cl      *closer
	mode    Mode
	toolIdx int  // stream index of the object tool's call, or -1
	opened  bool // the reply's first bracket has arrived
	failed  bool // the closer failed; the fold stops
}

func (f *fold) begin(mode Mode) {
	if f.cl == nil {
		f.cl, _ = newCloser(f.d.c.Schema)
	} else {
		f.cl.reset()
	}
	f.mode, f.toolIdx, f.opened, f.failed = mode, -1, false, false
}

func (f *fold) add(ev fantasy.Event) item {
	it := item{ev: ev}
	var delta string
	switch ev.Kind {
	case fantasy.EventPartStart:
		if f.mode == ModeTool && f.toolIdx < 0 && ev.Part != nil && ev.Part.Kind == fantasy.PartToolCall &&
			ev.Part.ToolCall != nil && ev.Part.ToolCall.Name == f.d.name {
			f.toolIdx = ev.Index
		}
		return it
	case fantasy.EventTextDelta:
		if f.mode == ModeTool {
			return it
		}
		delta = ev.Delta
	case fantasy.EventToolInputDelta:
		if f.mode != ModeTool || ev.Index != f.toolIdx {
			return it
		}
		delta = ev.Delta
	default:
		return it
	}
	if f.failed {
		return it
	}
	if !f.opened {
		// Prose or a code fence may precede the object.
		i := strings.IndexByte(delta, f.d.open)
		if i < 0 {
			return it
		}
		delta, f.opened = delta[i:], true
	}
	if err := f.cl.feed(delta); err != nil {
		f.failed = true
		it.foldErr = err
		return it
	}
	it.doc, it.changed = f.cl.closed()
	return it
}
