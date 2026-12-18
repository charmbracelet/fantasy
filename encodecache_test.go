package fantasy

import (
	"sync"
	"testing"
)

// TestEncodeCacheNeverLeftHeld: Lock hands back its own unlock, so an
// encoder that returns early or panics cannot wedge a cache; a cache that
// was never Bound is valid and simply reports its state as absent.
func TestEncodeCacheNeverLeftHeld(t *testing.T) {
	var c EncodeCache
	if got := c.Bind(nil); got {
		t.Fatal("Bind(nil) claims a cacheable model")
	}
	st, unlock, ok := c.Lock()
	if !ok {
		t.Fatal("first Lock on a fresh cache failed")
	}
	if st != nil {
		t.Fatalf("unbound cache holds state %v", st)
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
	var nilc *EncodeCache
	if _, _, ok := nilc.Lock(); ok {
		t.Fatal("nil cache reported itself locked")
	}
}

// TestEncodeCacheConcurrent: many goroutines through one cache; every
// acquires/releases its own unlock, so the cache is free at the end.
func TestEncodeCacheConcurrent(t *testing.T) {
	var c EncodeCache
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 500 {
				if _, unlock, ok := c.Lock(); ok {
					unlock()
				}
			}
		}()
	}
	wg.Wait()
	if _, _, ok := c.Lock(); !ok {
		t.Fatal("cache left held after concurrent use")
	}
	c.unlock()
}
