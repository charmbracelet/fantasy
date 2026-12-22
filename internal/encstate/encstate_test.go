package encstate

import (
	"sync"
	"testing"
)

// TestNeverLeftHeld: Lock hands back its own unlock, so an encoder that
// returns early or panics cannot wedge a cache.
func TestNeverLeftHeld(t *testing.T) {
	c := New("state")
	st, unlock, ok := c.Lock()
	if !ok || st != "state" {
		t.Fatalf("first Lock on a fresh cache: %v, %v", st, ok)
	}
	if _, _, ok := c.Lock(); ok {
		t.Fatal("second Lock succeeded while held")
	}
	unlock()
	unlock() // idempotent: a deferred plus explicit unlock must not wedge it
	_, second, ok := c.Lock()
	if !ok {
		t.Fatal("Lock failed after unlock")
	}
	unlock() // a stale unlock must not release the second holder
	if _, _, ok := c.Lock(); ok {
		t.Fatal("a stale unlock released a later request's lock")
	}
	second()

	// A nil cache is usable: encoders call Lock unconditionally.
	if _, _, ok := (*Cache)(nil).Lock(); ok {
		t.Fatal("nil cache reported itself locked")
	}
}

// TestConcurrent: many goroutines through one cache; each releases its own
// unlock, so the cache is free at the end.
func TestConcurrent(t *testing.T) {
	c := New(nil)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 500 {
				if _, unlock, ok := c.Lock(); ok {
					unlock()
				}
			}
		})
	}
	wg.Wait()
	if _, _, ok := c.Lock(); !ok {
		t.Fatal("cache left held after concurrent use")
	}
}
