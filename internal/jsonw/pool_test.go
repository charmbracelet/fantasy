package jsonw

import (
	"runtime"
	"testing"
)

// TestBufferResetReserve: Reset replaces a too-small buffer with one big
// enough for the predicted next body (last length plus its growth step,
// doubled), and keeps a buffer that already fits.
func TestBufferResetReserve(t *testing.T) {
	var b Buffer
	b.B = make([]byte, 1000, 1000)
	b.Done()
	b.delta = 500
	got := b.Reset()
	if len(got) != 0 || cap(got) < 2*(1000+500) {
		t.Fatalf("Reset: len %d cap %d, want empty with cap >= 3000", len(got), cap(got))
	}
	b.B = make([]byte, 1500, 4000)
	b.Done() // last 1500, delta 500: fit 2000 already fits in 4000
	got = b.Reset()
	if len(got) != 0 || cap(got) != 4000 {
		t.Fatalf("Reset: len %d cap %d, want empty with cap 4000", len(got), cap(got))
	}
}

// TestPoolPutSlack: a buffer wildly oversized for its body is dropped, so
// a huge request cannot pin its buffer for later small ones; a buffer
// with sane slack is returned and reused.
func TestPoolPutSlack(t *testing.T) {
	var p Pool
	big := p.Get()
	big.B = make([]byte, 100, 1<<20)
	p.Put(big)
	if got := p.Get(); got == big {
		t.Errorf("kept a 1 MiB buffer for a 100-byte body")
	}
	ok := p.Get()
	ok.B = make([]byte, 1000, 1500)
	// sync.Pool keeps a slot per processor, so a goroutine that moves
	// between Put and Get may be handed a different buffer. One processor
	// keeps the two on the same slot; a garbage collection between them can
	// still empty the pool, so try more than once.
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	for range 100 {
		p.Put(ok)
		if got := p.Get(); got == ok {
			return
		}
	}
	t.Errorf("did not reuse a buffer with sane slack")
}
