package brotli

import (
	"bytes"
	"math/rand/v2"
	"sync"
	"testing"
)

// patterned returns n bytes drawn from an alphabet of k letters; k=16
// gives short dictionary matches, so a tail produces many commands.
func patterned(n, k int, seed uint64) []byte {
	rng := rand.New(rand.NewPCG(seed, seed+1))
	b := make([]byte, n)
	for i := range b {
		b[i] = byte('a' + rng.Uint32()%uint32(k))
	}
	return b
}

// encodeWithScratch runs encodePrefixed with s as the only scratch the
// pool can supply, so the test can inspect s after the encode without
// depending on sync.Pool retaining it (which -race deliberately weakens).
func encodeWithScratch(t *testing.T, s *prefixScratch, chunks [][]byte, body []byte, k int) ([]byte, bool) {
	t.Helper()
	prefixPool = sync.Pool{New: func() any { return s }}
	// The pool is a package global: leave a fresh one behind, or every
	// later encode (in this run or the next -count iteration) would get
	// this one scratch from New and share it across goroutines.
	t.Cleanup(func() { prefixPool = sync.Pool{} })
	return encodePrefixed(nil, chunks, body, k)
}

func TestPrefixScratchShrinksAfterLargeEncode(t *testing.T) {
	dict := patterned(4<<20, 16, 1)
	tail := patterned(512<<10, 16, 2)
	body := append(bytes.Clone(dict), tail...)
	chunks := splitChunks(dict, chunkSize)

	s := new(prefixScratch)
	out, ok := encodeWithScratch(t, s, chunks, body, len(dict))
	if !ok {
		t.Fatal("encodePrefixed refused a 4 MiB + 512 KiB body")
	}
	if cap(s.cmds) > maxPooledCmds || cap(s.prev) > maxPooledPrev || cap(s.dictTab) > maxPooledDict {
		t.Fatalf("scratch kept past pool caps: cmds=%d prev=%d dictTab=%d (caps %d/%d/%d)",
			cap(s.cmds), cap(s.prev), cap(s.dictTab), maxPooledCmds, maxPooledPrev, maxPooledDict)
	}

	// Shrinking must not change the bytes: a fresh scratch gives the same
	// stream, and it still decodes to body.
	out2, ok := encodeWithScratch(t, new(prefixScratch), chunks, body, len(dict))
	if !ok || !bytes.Equal(out, out2) {
		t.Fatal("encode output changed after shrinking scratch")
	}
	if got, err := decodeWithDict(dict, out); err != nil || !bytes.Equal(got, body) {
		t.Fatalf("decoded stream differs: %v", err)
	}
}

func TestPrefixScratchKeepsSmallBuffers(t *testing.T) {
	dict := patterned(64<<10, 16, 3)
	tail := patterned(4<<10, 16, 4)
	body := append(bytes.Clone(dict), tail...)
	chunks := splitChunks(dict, chunkSize)

	s := new(prefixScratch)
	if _, ok := encodeWithScratch(t, s, chunks, body, len(dict)); !ok {
		t.Fatal("encodePrefixed refused a small body")
	}
	if cap(s.cmds) == 0 || cap(s.prev) == 0 || cap(s.dictTab) == 0 {
		t.Fatalf("small encode did not keep its scratch: cmds=%d prev=%d dictTab=%d",
			cap(s.cmds), cap(s.prev), cap(s.dictTab))
	}
	if cap(s.cmds) > maxPooledCmds || cap(s.prev) > maxPooledPrev || cap(s.dictTab) > maxPooledDict {
		t.Fatalf("small encode exceeded caps: cmds=%d prev=%d dictTab=%d",
			cap(s.cmds), cap(s.prev), cap(s.dictTab))
	}
}
