package object

import (
	"context"
	"errors"
	"iter"
	"runtime"
	"strings"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonshape"
)

// StreamResult is a call in progress. Nothing is sent until the first of
// Partial, Events or Result is used. It is for one goroutine.
//
// The three methods read one underlying stream: an item goes to whichever
// call pulled it, so drive it with one of Partial and Events, then call
// Result, which drains whatever is left and reports the outcome. A
// consumer that stops early may call Close; one that forgets does not leak
// the call's goroutine and response: they are released when the
// StreamResult is garbage collected, but a Close frees them at once.
type StreamResult[T any] struct {
	ctx context.Context
	m   fantasy.Model
	c   Call
	st  *streamState[T]
}

// streamState is everything the call's coroutine touches. The coroutine
// holds it, never the StreamResult, so an abandoned StreamResult can be
// collected and its cleanup can stop the coroutine.
type streamState[T any] struct {
	next       func() (item, bool)
	stop       func()
	prepareErr error // the call could not be prepared, so no coroutine runs
	done       bool
	res        *Result[T]
	err        error
}

// item is what one pull delivers: an event, or an error that ended the
// model's stream, and the closed partial document when it changed.
type item struct {
	ev      fantasy.Event
	srcErr  error  // the model's stream failed
	foldErr error  // the reply cannot be folded into an object
	doc     []byte // the closed document, valid until the next pull
	changed bool   // doc differs from the last item's
	restart bool   // a new attempt began: earlier partials no longer apply
	final   bool   // the attempt finished; doc is what it ended with
}

// Stream is Generate with progress: it sends the call and folds the
// reply's deltas (text in native and text mode, the object tool's input
// in tool mode) into partial objects as they arrive.
func Stream[T any](ctx context.Context, m fantasy.Model, c Call) *StreamResult[T] {
	return &StreamResult[T]{ctx: ctx, m: m, c: c}
}

// start launches the call as a coroutine the consumers pull from.
func (s *StreamResult[T]) start() {
	if s.st != nil {
		return
	}
	st := &streamState[T]{}
	s.st = st
	t, err := prepare[T](s.m, s.c)
	if err != nil {
		st.prepareErr, st.err, st.done = err, err, true
		return
	}
	ctx, d := s.ctx, t.d
	f := &fold{d: d, toolIdx: -1}
	var yield func(item) bool
	d.begin = f.begin
	d.event = func(ev fantasy.Event) bool { return yield(f.add(ev)) }
	d.fault = func(err error) { yield(item{srcErr: err}) }
	st.next, st.stop = iter.Pull(iter.Seq[item](func(y func(item) bool) {
		yield = y
		out, err := d.run(ctx)
		if err != nil {
			st.err = err
			return
		}
		st.res = t.result(out)
	}))
	runtime.AddCleanup(s, func(st *streamState[T]) {
		if !st.done {
			st.done = true
			// Off the cleanup goroutine, which every finalizer shares: a
			// teardown that blocks would stall it.
			go st.stop()
		}
	}, st)
}

// pulled returns the next item; false means the call has ended.
func (s *StreamResult[T]) pulled() (item, bool) {
	s.start()
	st := s.st
	if st.done {
		return item{}, false
	}
	it, ok := st.next()
	if !ok {
		st.done = true
		st.stop()
	}
	return it, ok
}

// Close ends a call the consumer abandoned and releases its response. The
// outcome is then an error that matches context.Canceled. It is not needed
// after Result.
func (s *StreamResult[T]) Close() {
	if s.st == nil {
		// Never started: end it here, so nothing is ever sent.
		s.st = &streamState[T]{done: true, err: &Error{Cause: stopped{}}}
		return
	}
	if st := s.st; !st.done {
		st.done = true
		st.stop() // the coroutine unwinds, recording its error
		if st.err == nil && st.res == nil {
			st.err = &Error{Cause: stopped{}}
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
				if s.st.prepareErr != nil {
					yield(fantasy.Event{}, s.st.prepareErr)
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

// Partial decoding is throttled so its cost stays linear in the reply:
// each decode reads the whole document, so decoding after every delta
// would be quadratic. Documents up to partialAlways bytes are decoded at
// every change; beyond that a value is decoded when the document has grown
// by a quarter since the last decode, and always when the attempt ends.
const partialAlways = 4096

// Partial yields the object as far as it is known: the first value is the
// empty object, then every complete member and element, never a
// half-written string or number. A value is yielded only when its JSON
// differs from the last one's. Of a large document (over 4 KiB) it yields
// only each 25% of growth, and the final state, so a stream of many small
// deltas costs a linear, not quadratic, amount of decoding. After a retry,
// or a model restarting its response (a second EventStart), the partials
// start over.
//
// Failures are yielded as (zero, err), not dropped: a reply that cannot
// be folded into an object, a partial that does not decode into T, and an
// error that ends the model's stream. Partials follow Result's repair rule
// (see [Call.Repair]): with an effective Repair the object is found inside
// prose; without one (ModeNative by default, or DisableRepair) the reply
// must be exactly the JSON. Partials are not checked for required members,
// which arrive late, nor by Validate; Result is the authority on the
// final object.
func (s *StreamResult[T]) Partial() iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		var zero T
		last, lastErr := -1, ""
		decode1 := func(doc []byte) bool { // false: stop
			var t T
			if err := decode(doc, &t); err != nil {
				// The same failure on every later decode is told once.
				if msg := err.Error(); msg != lastErr {
					lastErr = msg
					return yield(zero, err)
				}
				return true
			}
			lastErr = ""
			return yield(t, nil)
		}
		for {
			it, ok := s.pulled()
			if !ok {
				if s.st.prepareErr != nil {
					yield(zero, s.st.prepareErr)
				}
				return
			}
			if it.restart {
				last = -1
			}
			cont := true
			switch {
			case it.srcErr != nil:
				cont = yield(zero, it.srcErr)
			case it.foldErr != nil:
				cont = yield(zero, it.foldErr)
			case it.final && it.doc != nil && len(it.doc) != last,
				it.changed && (len(it.doc) <= partialAlways || len(it.doc) >= last+last/4):
				last = len(it.doc)
				cont = decode1(it.doc)
			}
			if !cont {
				return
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
	st := s.st
	if st.res == nil && st.err == nil {
		st.err = &Error{Cause: errors.New("object: the call ended without a result")}
	}
	if st.err != nil {
		return nil, st.err
	}
	return st.res, nil
}

// fold turns the events of the attempts into closed partial documents.
type fold struct {
	d       *driver
	cl      *closer
	mode    Mode
	open    byte // the byte that starts the root value, to skip prose before it; '`' skips only a code fence; 0 for none
	fenced  bool // inside the opening line of that fence
	toolIdx int  // stream index of the object tool's call, or -1
	opened  bool // the reply's first bracket has arrived
	failed  bool // the closer failed; the fold stops
	restart bool // the next item opens an attempt
}

func (f *fold) begin(mode Mode) {
	if f.cl == nil {
		f.cl = newCloser(f.d.shape)
	} else {
		f.cl.reset()
	}
	f.mode, f.toolIdx, f.opened, f.failed, f.restart = mode, -1, false, false, true
	// Where Result could repair prose away, the fold finds the object in
	// it; where it could not, the reply must be exactly the document.
	tolerant := f.d.repairFor(mode) != nil
	f.cl.strict, f.open = !tolerant, 0
	f.fenced = false
	switch {
	case !tolerant:
	case f.d.shape.Kinds == jsonshape.KindObject:
		f.open = '{'
	case f.d.shape.Kinds == jsonshape.KindArray:
		f.open = '['
	default:
		// No one byte starts every such root, so prose stays; only a
		// fence is skipped, as JSONRepair does.
		f.open = '`'
	}
}

func (f *fold) add(ev fantasy.Event) item {
	if ev.Kind == fantasy.EventStart {
		// The model may restart its response within an attempt.
		f.begin(f.mode)
	}
	it := item{ev: ev, restart: f.restart}
	f.restart = false
	var delta string
	switch ev.Kind {
	case fantasy.EventPartStart:
		if f.mode == ModeTool && f.toolIdx < 0 && ev.Part != nil && ev.Part.Kind == fantasy.PartToolCall &&
			ev.Part.ToolCall != nil && ev.Part.ToolCall.Name == f.d.name {
			f.toolIdx = ev.Index
		}
		return it
	case fantasy.EventFinish:
		if !f.failed {
			it.final = true
			it.doc, _ = f.cl.closed()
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
	if !f.opened && f.open == '`' {
		// No JSON value starts with a backtick, so one opens a fence.
		if !f.fenced {
			if delta = strings.TrimLeft(delta, " \t\r\n"); delta == "" {
				return it
			}
			f.fenced, f.opened = delta[0] == '`', delta[0] != '`'
		}
		if f.fenced {
			i := strings.IndexByte(delta, '\n')
			if i < 0 {
				return it
			}
			delta, f.opened = delta[i+1:], true
		}
	}
	if !f.opened && f.open != 0 {
		// Prose or a code fence may precede the object.
		i := strings.IndexByte(delta, f.open)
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
