package brotli

import (
	"cmp"
	"math/bits"
	"slices"
)

// This file writes the parts of the brotli format (RFC 7932) the prefix
// encoder needs: an LSB-first bit writer and prefix codes. go-brrr has no
// API to start a stream at an offset, so the dictionary fast path writes
// its own meta-blocks.

type bitWriter struct {
	buf  []byte
	acc  uint64
	nacc uint
}

// write appends the low n bits of v; n must be at most 32.
func (w *bitWriter) write(n uint, v uint64) {
	w.acc |= v << w.nacc
	w.nacc += n
	if w.nacc >= 32 {
		w.buf = append(w.buf, byte(w.acc), byte(w.acc>>8), byte(w.acc>>16), byte(w.acc>>24))
		w.acc >>= 32
		w.nacc -= 32
	}
}

// align pads with zero bits to a byte boundary and flushes.
func (w *bitWriter) align() {
	for w.nacc > 0 {
		w.buf = append(w.buf, byte(w.acc))
		w.acc >>= 8
		w.nacc -= min(w.nacc, 8)
	}
	w.acc = 0
}

// bitLen is the number of bits written so far.
func (w *bitWriter) bitLen() int { return len(w.buf)*8 + int(w.nacc) }

// prefixCode is a canonical prefix code over one alphabet.
type prefixCode struct {
	depth []uint8
	code  []uint16
}

func (p *prefixCode) put(w *bitWriter, sym int) {
	w.write(uint(p.depth[sym]), uint64(p.code[sym]))
}

// huffLengths fills depth with a complete prefix code no deeper than limit
// for the symbols with nonzero counts. Like C brotli, it flattens a code
// that is too deep by raising small counts to a floor and rebuilding.
func huffLengths(hist []uint32, limit uint8, depth []uint8, scratch *huffScratch) {
	clear(depth)
	leaves := scratch.leaves[:0]
	for s, c := range hist {
		if c > 0 {
			leaves = append(leaves, leaf{c, uint16(s)})
		}
	}
	scratch.leaves = leaves
	if len(leaves) < 2 {
		for _, l := range leaves {
			depth[l.sym] = 1
		}
		return
	}
	slices.SortFunc(leaves, func(a, b leaf) int {
		if c := cmp.Compare(a.count, b.count); c != 0 {
			return c
		}
		return cmp.Compare(a.sym, b.sym)
	})
	n := len(leaves)
	for floor := uint32(1); ; floor *= 2 {
		// Two-queue Huffman: leaves in count order, then internal nodes,
		// which are created in nondecreasing count order.
		count := scratch.count[:0]
		for _, l := range leaves {
			count = append(count, max(l.count, floor))
		}
		parent := resize(scratch.parent, 2*n-1)
		li, ii := 0, n
		pick := func() int {
			if li < n && (ii >= len(count) || count[li] <= count[ii]) {
				li++
				return li - 1
			}
			ii++
			return ii - 1
		}
		for len(count) < 2*n-1 {
			a, b := pick(), pick()
			parent[a], parent[b] = int32(len(count)), int32(len(count))
			count = append(count, count[a]+count[b])
		}
		d := resize(scratch.d, 2*n-1)
		deepest := uint8(0)
		for i := 2*n - 3; i >= 0; i-- {
			d[i] = d[parent[i]] + 1
			if i < n {
				deepest = max(deepest, d[i])
			}
		}
		scratch.count, scratch.parent, scratch.d = count, parent, d
		if deepest <= limit {
			for i, l := range leaves {
				depth[l.sym] = d[i]
			}
			return
		}
	}
}

type leaf struct {
	count uint32
	sym   uint16
}

type huffScratch struct {
	leaves []leaf
	count  []uint32
	parent []int32
	d      []uint8
}

// canonical assigns codes in order of (depth, symbol), bit-reversed for
// the LSB-first stream.
func canonical(depth []uint8, code []uint16) {
	var perLen [16]uint16
	for _, d := range depth {
		perLen[d]++
	}
	perLen[0] = 0
	var next [16]uint16
	c := uint16(0)
	for l := 1; l < 16; l++ {
		c = (c + perLen[l-1]) << 1
		next[l] = c
	}
	for s, d := range depth {
		if d > 0 {
			code[s] = bits.Reverse16(next[d]) >> (16 - d)
			next[d]++
		}
	}
}

// writePrefixCode builds a code for hist and stores it (RFC 7932 3.4/3.5).
// alphabetBits is the symbol width of simple codes.
func writePrefixCode(w *bitWriter, hist []uint32, alphabetBits uint, p *prefixCode, scratch *huffScratch) {
	clear(p.code)
	var used [4]int
	n := 0
	for s, c := range hist {
		if c > 0 {
			if n < 4 {
				used[n] = s //nolint:gosec // n < len(used) here
			}
			n++
		}
	}
	if n <= 1 {
		// A one-symbol code costs no bits per symbol.
		clear(p.depth)
		w.write(2, 1)
		w.write(2, 0)
		w.write(alphabetBits, uint64(used[0]))
		return
	}
	huffLengths(hist, 15, p.depth, scratch)
	canonical(p.depth, p.code)
	if n <= 4 {
		syms := used[:n]
		// Shorter codes first; the decoder sorts equal lengths itself.
		slices.SortStableFunc(syms, func(a, b int) int { return int(p.depth[a]) - int(p.depth[b]) })
		w.write(2, 1)
		w.write(2, uint64(n-1))
		for _, s := range syms {
			w.write(alphabetBits, uint64(s))
		}
		if n == 4 {
			tree := uint64(0)
			if p.depth[syms[0]] == 1 {
				tree = 1
			}
			w.write(1, tree)
		}
		return
	}
	writeComplex(w, p.depth, scratch)
}

// writeComplex stores code lengths with zero runs as code 17; symbols past
// the last used one are implied (the decoder stops once the code is full).
func writeComplex(w *bitWriter, depth []uint8, scratch *huffScratch) {
	// The order code length code lengths are stored in, and the fixed code
	// for those lengths (RFC 7932 3.5).
	codeLengthOrder := [18]uint8{1, 2, 3, 4, 0, 5, 17, 6, 16, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	clLenSym := [6]uint8{0, 7, 3, 2, 1, 15}
	clLenBits := [6]uint8{2, 4, 3, 2, 2, 4}
	last := len(depth) - 1
	for depth[last] == 0 {
		last--
	}
	type token struct{ sym, extra uint8 }
	var tokensBuf [704]token
	tokens := tokensBuf[:0]
	for i := 0; i <= last; {
		if depth[i] != 0 {
			tokens = append(tokens, token{depth[i], 0})
			i++
			continue
		}
		run := 0
		for depth[i+run] == 0 {
			run++
		}
		i += run
		if run == 11 {
			tokens = append(tokens, token{0, 0})
			run--
		}
		if run < 3 {
			for range run {
				tokens = append(tokens, token{0, 0})
			}
			continue
		}
		// Consecutive 17s multiply (RFC 7932 3.5), most significant first.
		start := len(tokens)
		run -= 3
		for {
			tokens = append(tokens, token{17, uint8(run & 7)})
			run >>= 3
			if run == 0 {
				break
			}
			run--
		}
		slices.Reverse(tokens[start:])
	}
	var hist [18]uint32
	for _, t := range tokens {
		hist[t.sym]++
	}
	var clDepth [18]uint8
	var clCode [18]uint16
	huffLengths(hist[:], 5, clDepth[:], scratch)
	canonical(clDepth[:], clCode[:])
	used := 0
	for _, d := range clDepth {
		if d > 0 {
			used++
		}
	}
	skip := 0
	if clDepth[codeLengthOrder[0]] == 0 && clDepth[codeLengthOrder[1]] == 0 {
		skip = 2
		if clDepth[codeLengthOrder[2]] == 0 {
			skip = 3
		}
	}
	stored := 18
	if used > 1 {
		for clDepth[codeLengthOrder[stored-1]] == 0 {
			stored--
		}
	}
	w.write(2, uint64(skip))
	for _, s := range codeLengthOrder[skip:stored] {
		l := clDepth[s]
		w.write(uint(clLenBits[l]), uint64(clLenSym[l]))
	}
	if used == 1 {
		// A single code length symbol is read with zero bits.
		clear(clDepth[:])
	}
	for _, t := range tokens {
		w.write(uint(clDepth[t.sym]), uint64(clCode[t.sym]))
		if t.sym == 17 {
			w.write(3, uint64(t.extra))
		}
	}
}

// resize returns s with length n, zeroed, reusing its array if it fits.
func resize[T any](s []T, n int) []T {
	if cap(s) < n {
		return make([]T, n)
	}
	s = s[:n]
	clear(s)
	return s
}
