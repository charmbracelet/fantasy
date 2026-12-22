package fantasy

import "charm.land/fantasy/v2/internal/encstate"

// EncodeCache lets a model's request encoder reuse, on the next request
// of a conversation, the bytes it wrote for messages and tools that have
// not changed. An agent re-sends its whole append-only history every step;
// with a cache, each step encodes only what it added or edited, not the
// megabytes before it.
//
// The cache never changes what is sent: encoders compare every element of
// the wire request with a private deep copy of what they encoded last
// time, field by field, and reuse bytes only when the two are equal.
// Anything else, including in-place edits of byte slices and maps,
// middleware or Adapter.Prepare rewrites, moved cache hints and reasoning
// a different target model would drop, is encoded afresh.
//
// Make one with NewEncodeCache and set Request.EncodeCache to it on every
// request of one conversation; agent.Agent does this for each State. A
// cache holds about one request's worth of encoded bytes and is safe for
// concurrent use: a request that finds it in use encodes without it. Use
// one value, shared by pointer: it must not be copied (go vet reports it).
// The zero value is valid and never hits.
type EncodeCache encstate.Cache

// NewEncodeCache returns a cache for requests to m, or to the first model
// down m's Unwrap() Model chain (see Describe) whose encoder can use one.
// It returns nil, which Request.EncodeCache takes to mean no cache, when
// there is none. The cache belongs to that model's API: requests to
// another API's model may carry it but encode without it, so make a new
// one after switching.
func NewEncodeCache(m Model) *EncodeCache {
	for m != nil {
		if s, ok := m.(encstate.Source); ok {
			return (*EncodeCache)(encstate.New(s.EncodeState()))
		}
		u, ok := m.(interface{ Unwrap() Model })
		if !ok {
			break
		}
		m = u.Unwrap()
	}
	return nil
}
