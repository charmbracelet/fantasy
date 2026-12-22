// Package encstate is what fantasy.EncodeCache holds, kept here so that
// only the api packages can reach it: fantasy.EncodeCache is a defined type
// over Cache, and an encoder converts its pointer back to call Lock. It
// imports nothing of fantasy, which imports it.
package encstate

import "sync/atomic"

// State is an encoder's own memory of its last request. Encoders check
// that a State is theirs by its type.
type State any

// Source is implemented by models whose encoder can use a cache: the api
// clients. Only fantasy.NewEncodeCache calls EncodeState, so programs that
// never make a cache link none of the caching code.
type Source interface {
	EncodeState() State
}

// Cache is a State one request at a time may use.
type Cache struct {
	_     [0]func() // not comparable, which spares every binary an equality function
	_     noCopy    // go vet rejects a copy: it would share state but own a fresh busy flag
	busy  uint32    // atomic; atomic.Bool's methods would add type data too
	state State
}

// noCopy is the copylocks marker from cmd/go/internal/vet: a type with Lock
// and Unlock methods must not be copied.
type noCopy struct{}

func (*noCopy) Lock()   {}
func (*noCopy) Unlock() {}

// New returns a free cache holding s.
func New(s State) *Cache { return &Cache{state: s} }

// Lock returns, if c is free, the held state and the func that unlocks c;
// ok is false for a nil c and while another request holds it, and then the
// caller encodes without a cache. Defer unlock so an early return or a
// panic cannot leave c held. It is safe to call more than once: only the
// first call releases, so a stale func can never unlock a later request.
// The state stays in c: an encoder's state owns its memory, so there is
// nothing to store back and no write barrier in the encoder's code.
func (c *Cache) Lock() (state State, unlock func(), ok bool) {
	if c == nil || atomic.SwapUint32(&c.busy, 1) != 0 {
		return nil, nil, false
	}
	var once uint32
	return c.state, func() {
		if atomic.CompareAndSwapUint32(&once, 0, 1) {
			atomic.StoreUint32(&c.busy, 0)
		}
	}, true
}
