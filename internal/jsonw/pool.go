package jsonw

import "sync"

// Encoding buffers are recycled across requests. Agent sessions encode a
// history that grows by one tool result per step, so a buffer that merely
// fits the previous body makes append grow and copy it again mid-encode.
// Buffer remembers the last body's length and how much it grew, so Reset
// can reserve room for the next body up front with one allocation and let
// the encoder append without reallocating.

const (
	// maxRetained is the largest buffer kept in a Pool; a larger body is
	// too big to hold between requests.
	maxRetained = 64 << 20
	// slack keeps a retained buffer from being wildly oversized for a
	// later small request (64 MiB held for a 200 KiB body). Reset targets
	// twice the predicted body, and prediction can overshoot when growth
	// slows, so allow some room above 2x.
	slackPad = 64 << 10
)

// Pool recycles request encoding buffers.
type Pool struct{ p sync.Pool }

// Buffer is one reusable encoding destination. After encoding, B holds
// the body; call Done once to record its length, then Put it back.
type Buffer struct {
	B []byte

	last  int // length of the last encoded body
	delta int // growth from the body before that to the last
}

// Get returns a buffer from the pool, or a new one.
func (p *Pool) Get() *Buffer {
	if b, _ := p.p.Get().(*Buffer); b != nil {
		return b
	}
	return new(Buffer)
}

// Put returns b to the pool unless its capacity is out of bounds for its
// body, so one huge request cannot pin a huge buffer for later small
// ones.
func (p *Pool) Put(b *Buffer) {
	n := cap(b.B)
	if n > maxRetained || n > 2*len(b.B)+slackPad {
		return
	}
	p.p.Put(b)
}

// Reset returns an empty slice to encode the next body into. When the
// previous encode was recorded, it predicts the new body's size from the
// last length and its growth step and, if the buffer is too small,
// replaces it with one twice that size before appending begins, so the
// body is written once instead of being copied as append grows the slice.
func (b *Buffer) Reset() []byte {
	if b.last > 0 {
		fit := b.last + b.delta
		if cap(b.B) < fit {
			b.B = make([]byte, 0, growCap(fit))
		}
	}
	b.B = b.B[:0]
	return b.B
}

// Done records the length of the body just encoded in B so the next
// Reset can size its buffer.
func (b *Buffer) Done() {
	n := len(b.B)
	if b.last > 0 {
		d := n - b.last
		if d < 0 {
			d = 0
		}
		b.delta = d
	}
	b.last = n
}

// growCap targets twice fit so one allocation leaves room for the next
// few growing bodies, bounded by maxRetained for bodies that would not be
// pooled anyway.
func growCap(fit int) int {
	if fit >= maxRetained {
		return fit
	}
	if fit > maxRetained/2 {
		return maxRetained
	}
	return 2 * fit
}
