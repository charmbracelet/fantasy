package fantasy

import "sync/atomic"

// EncodeCache lets a model's request encoder reuse, on the next request
// of a conversation, the bytes it wrote for messages and tools that have
// not changed. An agent re-sends its whole append-only history every
// step; with a cache, each step encodes only what it added (or edited),
// not the megabytes before it.
//
// The cache never changes what is sent. Encoders compare every element
// of the wire request with a private deep copy of the element they
// encoded last time, field by field, and reuse the bytes only when the
// two are equal; anything else, including in-place edits of byte slices
// and maps, middleware or Adapter.Prepare rewrites, moved cache hints and
// reasoning that a different target model would drop, is encoded afresh.
//
// Bind the cache to the model, then set Request.EncodeCache to it on
// every request of one conversation; agent.Agent does this for each
// State. A cache holds about one request's worth of encoded bytes. It is
// safe for concurrent use: a request that finds the cache in use by
// another encodes without it. The zero value is ready to Bind, and a cache
// must not be copied after first use (go vet reports it): use one value,
// shared by pointer. A cache that never had Bind called is valid and
// simply never hits.
type EncodeCache struct {
	_     [0]func() // not comparable, which spares every binary an equality function
	_     noCopy    // go vet rejects a copy after first use: a copy shares state but owns a fresh busy flag
	busy  uint32    // atomic; atomic.Bool's methods would add type data too
	state any
}

// noCopy is the copylocks marker from cmd/go/internal/vet: a type with Lock
// and Unlock methods must not be copied.
type noCopy struct{}

func (*noCopy) Lock()   {}
func (*noCopy) Unlock() {}

// encodeStater is implemented by models whose encoder can use an
// EncodeCache, such as the api clients: EncodeState returns prev when
// it is a state of theirs and a new one otherwise. Only Bind calls it, so
// programs that never bind a cache link none of the caching code.
type encodeStater interface {
	EncodeState(prev any) any
}

// Bind readies c for requests to m, or to the first model down m's
// Unwrap() Model chain (see Describe) whose encoder can use a cache, and
// reports whether there is one. A state another encoder left in c is
// replaced; call Bind again after switching models. A request whose
// encoder finds a state that is not its own encodes without the cache,
// and so does one that finds c in use, by a request or by Bind.
func (c *EncodeCache) Bind(m Model) bool {
	for m != nil {
		if s, ok := m.(encodeStater); ok {
			if st, unlock, ok := c.Lock(); ok {
				c.state = s.EncodeState(st)
				unlock()
			}
			return true
		}
		u, ok := m.(interface{ Unwrap() Model })
		if !ok {
			break
		}
		m = u.Unwrap()
	}
	return false
}

// Lock is for encoder implementations: if c is free, it returns the held
// state and the func that unlocks c; ok is false for a nil c and while
// another request holds it, and then the caller encodes without a cache.
// Unlock the returned func (usually with defer) so an early return or a
// panic cannot leave c held. It is safe to call more than once: only the
// first call releases, so a stale func can never unlock a later request.
// The state stays in c: an encoder's state owns its memory, so there is
// nothing to store back and no write barrier in the encoder's code.
func (c *EncodeCache) Lock() (state any, unlock func(), ok bool) {
	if c == nil || atomic.SwapUint32(&c.busy, 1) != 0 {
		return nil, nil, false
	}
	var once uint32
	return c.state, func() {
		if atomic.CompareAndSwapUint32(&once, 0, 1) {
			c.unlock()
		}
	}, true
}

// unlock lets the next request Lock c.
func (c *EncodeCache) unlock() { atomic.StoreUint32(&c.busy, 0) }
