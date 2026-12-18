package agent

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	"charm.land/fantasy/v2"
)

// Batch is the outcome of RunTools.
type Batch struct {
	// Results answers every call that is not pending, in call order.
	Results []fantasy.ToolResult
	// Pending holds calls the Policy deferred or whose tool has no Run.
	Pending []fantasy.ToolCall
	// Repaired holds the calls Agent.Repair fixed, as they now read;
	// State.Apply records them in the assistant message.
	Repaired []fantasy.ToolCall
	// Halt is set when a tool or Policy asked to end the run (ErrHalt).
	Halt bool
}

// eventBuffer bounds how far tools may run ahead of the consumer.
const eventBuffer = 16

const (
	slotOpen uint8 = iota
	slotDone
	slotPending
)

// batch is the shared state of one RunTools call. Each worker writes only
// its own slot; the dispatcher reads slots after every worker returned.
type batch struct {
	a        *Agent
	calls    []fantasy.ToolCall // as dispatched, after repair and Policy rewrites
	repaired []*fantasy.ToolCall
	results  []fantasy.ToolResult
	slots    []uint8
	halt     atomic.Bool
	confirm  confirmFunc // the caller's confirmer, if any

	events chan Event
	quit   chan struct{} // closed when the consumer stops reading
}

// RunTools runs one batch of calls, answering each exactly once or leaving
// it pending. Calls the API ran itself (Provider) are skipped: they get no
// result and no events. Events go to yield (which may be nil) on the
// calling goroutine; a slow consumer holds back tools when they report
// progress. If yield returns false or ctx ends, nothing is left pending:
// unanswered calls are answered as canceled. A single call runs on the
// calling goroutine, with the same events, order and Batch.
func (a *Agent) RunTools(ctx context.Context, calls []fantasy.ToolCall, yield func(Event) bool) Batch {
	if yield == nil {
		yield = func(Event) bool { return true }
	}
	// One call has no sibling to order against or overlap. A negative
	// MaxParallel keeps the goroutine path so it fails in make(chan) as before.
	if len(calls) == 1 && a.MaxParallel >= 0 {
		return a.runToolsOne(ctx, calls[0], yield)
	}
	return a.runToolsMany(ctx, calls, yield)
}

// runToolsOne runs a single call on the calling goroutine, yielding the
// same events in the same order as the goroutine path. With one call
// nothing can overlap it or depend on another call's ordering, so no
// goroutine, channels, WaitGroup or semaphore are needed. Policy, Repair
// and Confirm still run in the call's goroutine (here, the caller's)
// before/around its tool as documented; ctx cancellation and yield
// returning false are checked at the same points and panic recovery, Halt
// and Defer settle the same Batch.
func (a *Agent) runToolsOne(ctx context.Context, call fantasy.ToolCall, yield func(Event) bool) (out Batch) {
	defer func() {
		if p := recover(); p != nil {
			if yp, ok := p.(yieldPanic); ok {
				panic(yp.v)
			}
			panic(p)
		}
	}()
	s := oneRun{a: a, call: call}
	if !safeYield(yield, ToolStart{Call: s.call}) {
		return s.collect(true)
	}
	s.confirm, _ = ctx.Value(confirmKey{}).(confirmFunc)

	normalizeInput(&s.call)
	t := a.tool(s.call.Name)
	if err := callError(t, s.call); err != nil {
		if a.Repair == nil {
			td := s.settle(Result{}, err)
			if !safeYield(yield, td) {
				return s.collect(true)
			}
			return s.collect(false)
		}
		t = nil
	}

	parent := ctx
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	y := yieldState{yield: yield, cancel: cancel}
	stagePrefix, stageName := "tool ", s.call.Name
	defer func() {
		if p := recover(); p != nil {
			if _, ok := p.(yieldPanic); ok {
				panic(p)
			}
			if s.slot == slotOpen {
				s.finishSend(Result{}, fmt.Errorf("%s%s panicked: %v", stagePrefix, stageName, p), &y)
			}
			out = s.finish(parent, &y)
		}
	}()

	if err := runCtx.Err(); err != nil {
		s.finishSend(Result{}, err, &y)
		return s.finish(parent, &y)
	}
	if t == nil {
		stagePrefix = "repair of "
		var err error
		if t, err = s.repairSend(runCtx, &y); err != nil {
			s.finishSend(Result{}, err, &y)
			return s.finish(parent, &y)
		}
		stagePrefix, stageName = "tool ", s.call.Name
	}
	if p := a.Policy; p != nil {
		d := p(runCtx, s.call)
		if err := runCtx.Err(); err != nil {
			s.finishSend(Result{}, err, &y)
			return s.finish(parent, &y)
		}
		if d.Input != nil {
			if !d.Input.IsValid() || d.Input.Kind() != '{' {
				s.finishSend(Result{}, errors.New("invalid tool input from policy: not a JSON object"), &y)
				return s.finish(parent, &y)
			}
			s.call.Input = d.Input
		}
		switch d.Verdict {
		case Deny:
			s.finishSend(Result{}, deny(d), &y)
			return s.finish(parent, &y)
		case Defer:
			s.slot = slotPending
			return s.finish(parent, &y)
		}
	}
	if t.Run == nil {
		s.slot = slotPending
		return s.finish(parent, &y)
	}
	if err := runCtx.Err(); err != nil {
		s.finishSend(Result{}, err, &y)
		return s.finish(parent, &y)
	}
	cctx := runCtx
	if a.Confirm != nil || s.confirm != nil {
		cctx = context.WithValue(runCtx, confirmKey{}, confirmFunc(func(ctx context.Context, req any) error {
			return s.askSend(ctx, req, &y)
		}))
	}
	y.send(ToolRunning{CallID: s.call.ID})
	r, err := t.Run(cctx, s.call)
	s.finishSend(r, err, &y)
	return s.finish(parent, &y)
}

// yieldState delivers events synchronously and mirrors the goroutine
// path's abort on a false yield.
type yieldState struct {
	yield   func(Event) bool
	aborted bool
	cancel  context.CancelFunc
}

func (y *yieldState) send(e Event) {
	if y.aborted {
		return
	}
	if !safeYield(y.yield, e) {
		y.aborted = true
		y.cancel()
	}
}

// oneRun is the one-slot equivalent of batch for the fast path.
type oneRun struct {
	a        *Agent
	call     fantasy.ToolCall
	result   fantasy.ToolResult
	repaired *fantasy.ToolCall
	slot     uint8
	halt     bool
	confirm  confirmFunc
}

func (s *oneRun) settle(r Result, err error) ToolDone {
	if err != nil && errors.Is(err, ErrHalt) {
		s.halt = true
	}
	s.result = toolResult(s.call, r, err)
	s.slot = slotDone
	return ToolDone{Call: s.call, Result: s.result, Meta: r.Meta, Err: err}
}

func (s *oneRun) finishSend(r Result, err error, y *yieldState) {
	y.send(s.settle(r, err))
}

func (s *oneRun) repairSend(ctx context.Context, y *yieldState) (*Tool, error) {
	orig := s.call
	cause := callError(s.a.tool(orig.Name), orig)
	fixed, ok := s.a.Repair(ctx, orig, cause)
	if !ok {
		return nil, cause
	}
	fixed.ID = orig.ID
	t := s.a.tool(fixed.Name)
	if callError(t, fixed) != nil || !fixed.Input.IsValid() {
		return nil, cause
	}
	s.call = fixed
	s.repaired = &fixed
	y.send(ToolRepaired{Original: orig, Repaired: fixed})
	return t, nil
}

func (s *oneRun) askSend(ctx context.Context, req any, y *yieldState) error {
	y.send(ToolWaiting{CallID: s.call.ID, Request: req})
	var err error
	if s.a.Confirm != nil {
		err = s.a.Confirm(ctx, s.call, req)
	} else {
		err = s.confirm(ctx, req)
	}
	if err == nil {
		y.send(ToolRunning{CallID: s.call.ID})
	}
	return err
}

func (s *oneRun) finish(parent context.Context, y *yieldState) Batch {
	if y.aborted {
		return s.collect(true)
	}
	if err := parent.Err(); err != nil && s.slot == slotPending {
		td := s.settle(Result{}, err)
		if !safeYield(y.yield, td) {
			return s.collect(true)
		}
	}
	return s.collect(false)
}

func (s *oneRun) collect(canceled bool) Batch {
	out := Batch{Results: make([]fantasy.ToolResult, 0, 1), Halt: s.halt}
	if s.repaired != nil {
		out.Repaired = append(out.Repaired, *s.repaired)
	}
	switch {
	case s.slot == slotDone:
		out.Results = append(out.Results, s.result)
	case s.slot == slotPending && !canceled:
		out.Pending = append(out.Pending, s.call)
	default:
		out.Results = append(out.Results, toolResult(s.call, Result{}, context.Canceled))
	}
	return out
}

// yieldPanic carries a panic from the caller's yield callback through the
// fast path's panic recovery so it is not turned into a tool error.
type yieldPanic struct{ v any }

func safeYield(yield func(Event) bool, e Event) (ok bool) {
	defer func() {
		if p := recover(); p != nil {
			panic(yieldPanic{v: p})
		}
	}()
	return yield(e)
}

func (a *Agent) runToolsMany(ctx context.Context, calls []fantasy.ToolCall, yield func(Event) bool) Batch {
	b := &batch{a: a, calls: make([]fantasy.ToolCall, 0, len(calls))}
	b.calls = append(b.calls, calls...)
	b.results = make([]fantasy.ToolResult, len(b.calls))
	b.repaired = make([]*fantasy.ToolCall, len(b.calls))
	b.slots = make([]uint8, len(b.calls))
	for _, c := range b.calls {
		if !yield(ToolStart{Call: c}) {
			return b.collect(true)
		}
	}
	b.confirm, _ = ctx.Value(confirmKey{}).(confirmFunc)
	b.events = make(chan Event, min(len(b.calls)*3, eventBuffer))
	b.quit = make(chan struct{})

	parent := ctx
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wg        sync.WaitGroup
		par       = make(chan struct{}, cmp.Or(a.MaxParallel, 5))
		prev      chan struct{} // closed when the previous serial call has settled
		immediate []Event
	)
	for i := range b.calls {
		c := &b.calls[i]
		normalizeInput(c)
		t := a.tool(c.Name)
		if err := callError(t, *c); err != nil {
			if a.Repair == nil {
				immediate = append(immediate, b.settle(i, Result{}, err))
				continue
			}
			// The tool is known only after repair, so the call takes a
			// serial slot: it can never overlap a serial tool.
			t = nil
		}
		var wait, mine chan struct{}
		if t == nil || !t.Parallel {
			wait, mine = prev, make(chan struct{})
			prev = mine
		}
		wg.Go(func() { b.run(ctx, i, t, wait, mine, par) })
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()

	// abort unblocks producers before waiting for them.
	abort := func() Batch {
		close(b.quit)
		cancel()
		<-done
		return b.collect(true)
	}
	for _, e := range immediate {
		if !yield(e) {
			return abort()
		}
	}
	for running := true; running; {
		select {
		case e := <-b.events:
			if !yield(e) {
				return abort()
			}
		case <-done:
			running = false
		}
	}
	for drained := false; !drained; {
		select {
		case e := <-b.events:
			if !yield(e) {
				return abort()
			}
		default:
			drained = true
		}
	}
	// A canceled batch leaves nothing pending, so a canceled call can
	// never run on resume.
	if err := parent.Err(); err != nil {
		for i, s := range b.slots {
			if s == slotPending && !yield(b.settle(i, Result{}, err)) {
				return b.collect(true)
			}
		}
	}
	return b.collect(false)
}

// run settles call i in its own goroutine.
func (b *batch) run(ctx context.Context, i int, t *Tool, wait, mine, par chan struct{}) {
	if mine != nil {
		// Registered first so it runs last: the next serial call starts
		// only after this one has settled, even on panic.
		defer func() { gate(ctx, wait); close(mine) }()
	}
	stage := "tool " + b.calls[i].Name
	defer func() {
		if p := recover(); p != nil && b.slots[i] == slotOpen {
			b.finish(i, Result{}, fmt.Errorf("%s panicked: %v", stage, p))
		}
	}()
	c := &b.calls[i]
	if err := ctx.Err(); err != nil {
		b.finish(i, Result{}, err)
		return
	}
	if t == nil {
		stage = "repair of " + c.Name
		var err error
		if t, err = b.repair(ctx, i); err != nil {
			b.finish(i, Result{}, err)
			return
		}
		stage = "tool " + c.Name
	}
	if p := b.a.Policy; p != nil {
		d := p(ctx, *c)
		if err := ctx.Err(); err != nil {
			b.finish(i, Result{}, err)
			return
		}
		if d.Input != nil {
			if !d.Input.IsValid() || d.Input.Kind() != '{' {
				b.finish(i, Result{}, errors.New("invalid tool input from policy: not a JSON object"))
				return
			}
			c.Input = d.Input
		}
		switch d.Verdict {
		case Deny:
			b.finish(i, Result{}, deny(d))
			return
		case Defer:
			b.slots[i] = slotPending
			return
		}
	}
	if t.Run == nil {
		b.slots[i] = slotPending
		return
	}
	if mine != nil {
		gate(ctx, wait)
	} else {
		select {
		case par <- struct{}{}:
			defer func() { <-par }()
		case <-ctx.Done():
		}
	}
	if err := ctx.Err(); err != nil {
		b.finish(i, Result{}, err)
		return
	}
	cctx := ctx
	if b.a.Confirm != nil || b.confirm != nil {
		cctx = context.WithValue(ctx, confirmKey{}, confirmFunc(func(ctx context.Context, req any) error {
			return b.ask(ctx, *c, req)
		}))
	}
	b.send(ToolRunning{CallID: c.ID})
	r, err := t.Run(cctx, *c)
	b.finish(i, r, err)
}

// ask backs Confirm inside a tool, bracketing the wait with events.
func (b *batch) ask(ctx context.Context, c fantasy.ToolCall, req any) error {
	return b.askSend(ctx, c, req, b.send)
}

func (b *batch) askSend(ctx context.Context, c fantasy.ToolCall, req any, send func(Event)) error {
	send(ToolWaiting{CallID: c.ID, Request: req})
	var err error
	if b.a.Confirm != nil {
		err = b.a.Confirm(ctx, c, req)
	} else {
		err = b.confirm(ctx, req)
	}
	if err == nil {
		send(ToolRunning{CallID: c.ID})
	}
	return err
}

func gate(ctx context.Context, wait chan struct{}) {
	if wait == nil {
		return
	}
	select {
	case <-wait:
	case <-ctx.Done():
	}
}

// settle records call i's answer and returns its ToolDone.
func (b *batch) settle(i int, r Result, err error) ToolDone {
	if err != nil && errors.Is(err, ErrHalt) {
		b.halt.Store(true)
	}
	c := b.calls[i]
	b.results[i] = toolResult(c, r, err)
	b.slots[i] = slotDone
	return ToolDone{Call: c, Result: b.results[i], Meta: r.Meta, Err: err}
}

func (b *batch) finish(i int, r Result, err error) { b.finishSend(i, r, err, b.send) }

func (b *batch) finishSend(i int, r Result, err error, send func(Event)) {
	send(b.settle(i, r, err))
}

func (b *batch) send(e Event) {
	select {
	case b.events <- e:
	case <-b.quit:
	}
}

// collect builds the Batch once every worker has returned; canceled turns
// pending calls into canceled answers.
func (b *batch) collect(canceled bool) Batch {
	out := Batch{Results: make([]fantasy.ToolResult, 0, len(b.calls)), Halt: b.halt.Load()}
	for i, c := range b.calls {
		if r := b.repaired[i]; r != nil {
			out.Repaired = append(out.Repaired, *r)
		}
		switch {
		case b.slots[i] == slotDone:
			out.Results = append(out.Results, b.results[i])
		case b.slots[i] == slotPending && !canceled:
			out.Pending = append(out.Pending, c)
		default:
			out.Results = append(out.Results, toolResult(c, Result{}, context.Canceled))
		}
	}
	return out
}

func (a *Agent) tool(name string) *Tool {
	for i := range a.Tools {
		if a.Tools[i].Name == name {
			return &a.Tools[i]
		}
	}
	return nil
}
