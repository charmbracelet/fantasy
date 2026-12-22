// Package enccache is the shared half of fantasy.EncodeCache: a list
// whose elements' JSON is kept between requests and reused for elements
// that have not changed, plus the comparison and copy helpers the api
// packages build their element codecs from.
//
// Why reuse is exact. An api encoder writes each list element (a chat
// message, a responses item, a Gemini content) with a function of that
// element's value alone: it reads no other element, no request field and
// nothing left in the encoder but scratch space. List.Write reuses bytes
// only when Equal reports the element equal to a deep copy of the one
// those bytes were written from. Each package's Equal compares every
// field, nil-ness included, so Equal implies reflect.DeepEqual (its tests
// check this field by field), and its Clone shares only strings, which
// Go never mutates. So the reused bytes are the bytes the encoder would
// write now. Everything that makes an element depend on its neighbours
// or on the request (role merging, reasoning replay rules, moved cache
// breakpoints, Gemini's current-turn signatures) happens while
// converting to wire elements, before encoding, and simply shows up as a
// changed element.
package enccache

import (
	"bytes"
	"encoding/json/jsontext"
	"maps"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/encstate"
	"charm.land/fantasy/v2/internal/jsonw"
)

// Get returns a pooled encoding buffer and the EncodeCache state to encode
// with when ec is free: state is nil and unlock nil when there is no cache,
// it is in use, or its state belongs to another encoder, and the encoder
// then writes without it. unlock, when non-nil, must be deferred.
func Get(p *jsonw.Pool, ec *fantasy.EncodeCache) (b *jsonw.Buffer, state encstate.State, unlock func()) {
	b = p.Get()
	if st, unlock, ok := (*encstate.Cache)(ec).Lock(); ok {
		return b, st, unlock
	}
	return b, nil, nil
}

// Done finishes an encode into b: it records the body's length for the
// next Reset and returns the body with the func that returns b to p. On
// error b goes back to p and there is nothing to release.
func Done(p *jsonw.Pool, b *jsonw.Buffer, err error) (body []byte, release func(), err2 error) {
	b.Done()
	if err != nil {
		p.Put(b)
		return nil, nil, err
	}
	return b.B, func() { p.Put(b) }, nil
}

// List keeps the encoding of each element of one JSON array from the
// previous Write. Elements are matched by position: an agent's history
// only grows, so element i is usually the same message as last time.
type List[T any] struct {
	prev []T      // deep copies of the elements last written
	frag [][]byte // frag[i] is prev[i]'s encoding; nil when not kept
}

// Write appends xs to e as a JSON array, the bytes e.List(len(xs), ...)
// with write would give: an element equal to the one kept at its
// position is copied from the cache, any other is written with write and
// kept for next time. Elements written while e holds an error are not
// kept. The list then holds exactly xs, so memory stays at one request.
func (l *List[T]) Write(e *jsonw.Enc, xs []T, equal func(a, b *T) bool, clone func(*T) T, write func(*T)) {
	e.B = append(e.B, '[')
	for i := range xs {
		if i > 0 {
			e.B = append(e.B, ',')
		}
		x := &xs[i]
		if i < len(l.prev) && l.frag[i] != nil && equal(&l.prev[i], x) {
			e.B = append(e.B, l.frag[i]...)
			continue
		}
		clean, start := e.Err == nil, len(e.B)
		write(x)
		if i == len(l.prev) {
			var zero T
			l.prev, l.frag = append(l.prev, zero), append(l.frag, nil)
		}
		if !clean || e.Err != nil {
			var zero T
			l.prev[i], l.frag[i] = zero, nil
			continue
		}
		l.prev[i] = clone(x)
		l.frag[i] = keep(l.frag[i], e.B[start:])
	}
	clear(l.prev[len(xs):])
	clear(l.frag[len(xs):])
	l.prev, l.frag = l.prev[:len(xs)], l.frag[:len(xs)]
	e.B = append(e.B, ']')
}

// keep copies b, into old when it fits without wasting more than half.
func keep(old, b []byte) []byte {
	if cap(old) < len(b) || cap(old) > 2*len(b)+64 {
		old = make([]byte, 0, len(b))
	}
	return append(old[:0], b...)
}

// Bytes reports whether a and b are equal, telling nil from empty.
func Bytes(a, b []byte) bool { return (a == nil) == (b == nil) && bytes.Equal(a, b) }

// Ptr reports whether a and b are both nil or point to equal values.
func Ptr[T comparable](a, b *T) bool { return a == b || a != nil && b != nil && *a == *b }

// Slice reports whether a and b hold equal elements, telling nil from
// empty.
func Slice[T any](a, b []T, eq func(a, b *T) bool) bool {
	if len(a) != len(b) || (a == nil) != (b == nil) {
		return false
	}
	for i := range a {
		if !eq(&a[i], &b[i]) {
			return false
		}
	}
	return true
}

// Extra reports whether two Extra maps hold the same members, telling
// nil from empty for the maps and their values.
func Extra(a, b map[string]jsontext.Value) bool {
	if len(a) != len(b) || (a == nil) != (b == nil) {
		return false
	}
	for k, v := range a {
		w, ok := b[k]
		if !ok || !Bytes(v, w) {
			return false
		}
	}
	return true
}

// CloneExtra deep-copies an Extra map.
func CloneExtra(m map[string]jsontext.Value) map[string]jsontext.Value {
	if m == nil {
		return nil
	}
	c := maps.Clone(m)
	for k, v := range c {
		c[k] = CloneBytes(v)
	}
	return c
}

// CloneBytes copies b, keeping nil and empty apart.
func CloneBytes[S ~[]byte](b S) S {
	if b == nil {
		return nil
	}
	return append(S{}, b...)
}

// ClonePtr copies what p points to; the copy is shallow.
func ClonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// CloneSlice deep-copies s with clone, keeping nil and empty apart.
func CloneSlice[T any](s []T, clone func(*T) T) []T {
	if s == nil {
		return nil
	}
	c := make([]T, len(s))
	for i := range s {
		c[i] = clone(&s[i])
	}
	return c
}
