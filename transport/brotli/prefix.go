package brotli

import (
	"encoding/binary"
	"math/bits"
	"sync"
)

// The prefix path: an agent step's body is the previous body (the
// dictionary) with a small tail rewritten, yet go-brrr hashes every byte
// it is given, so a dcb stream for an 8 MiB step cost as much CPU as plain
// br. encodePrefixed instead writes the stream itself: meta-blocks that
// copy the shared prefix straight from the dictionary (one command per
// 16 MiB meta-block), then the rest compressed by a small greedy LZ77
// whose matches reach into the dictionary through a sparse index and into
// the recent output through hash chains. Distances follow the compound
// dictionary rules every shared-dictionary decoder implements (go-brrr,
// C brotli's BrotliDecoderAttachDictionary): a distance d beyond
// min(output so far, window) copies from the dictionary at offset
// len(dict) - (d - min(output so far, window)).

const (
	// maxBackward is the window lgwin gives, 2^lgwin - 16.
	maxBackward = 1<<lgwin - 16
	// maxDist is the longest distance codable with NPOSTFIX = NDIRECT = 0.
	maxDist      = 1<<26 - 4
	maxMetaBlock = 1 << 24
	// maxPrefixTail bounds the bytes after the shared prefix, absolutely
	// and as a fraction of the prefix: new content costs this parser about
	// 30 ns a byte against go-brrr's 15, while go-brrr also spends about
	// 2 ns on every prefix byte, so past k/8 go-brrr is as fast and its
	// output 2-5% smaller.
	maxPrefixTail  = 1 << 20
	prefixTailFrac = 8
	// lookback is how much output before the tail the hash chains index,
	// for short matches against the messages just before it.
	lookback = 128 << 10
	// dictStride indexes every 16th dictionary position: any dictionary
	// match of at least 16+8 bytes is found, and indexing 8 MiB stays
	// well under a millisecond.
	dictStride = 16
	localBits  = 16
	chainDepth = 32
	// niceLen ends the chain walk; goodLen cuts the lazy search's depth
	// (zlib's nice_match and good_match).
	niceLen  = 128
	goodLen  = 16
	minLocal = 4
	minDict  = 12
	// lazyMax: a match this long is taken without checking the next byte.
	lazyMax = 64
	// storeMax: positions inside longer matches are not indexed.
	storeMax = 256
)

// usePrefixPath reports whether a body of n bytes sharing its first k
// bytes with the dictionary goes through encodePrefixed.
func usePrefixPath(k, n int) bool {
	t := n - k
	return k > 0 && t <= maxPrefixTail && t*prefixTailFrac <= k
}

// dictView addresses the dictionary chunks as one byte sequence.
type dictView struct {
	chunks [][]byte
	off    [maxChunks + 1]int
	size   int
}

func newDictView(chunks [][]byte) *dictView {
	v := &dictView{chunks: chunks}
	for i, c := range chunks {
		v.off[i+1] = v.off[i] + len(c)
	}
	v.size = v.off[len(chunks)]
	return v
}

// tail returns the dictionary from c to the end of c's chunk.
func (v *dictView) tail(c int) []byte {
	i := min(c/chunkSize, len(v.chunks)-1)
	for c < v.off[i] {
		i--
	}
	for c >= v.off[i+1] {
		i++
	}
	return v.chunks[i][c-v.off[i]:]
}

// matchLen is how many leading bytes of b the dictionary holds at c.
func (v *dictView) matchLen(c int, b []byte) int {
	n := 0
	for n < len(b) && c < v.size {
		t := v.tail(c)
		m := commonLen(t, b[n:])
		n, c = n+m, c+m
		if m < len(t) {
			break
		}
	}
	return n
}

func commonLen(a, b []byte) int {
	n := min(len(a), len(b))
	i := 0
	for ; i+8 <= n; i += 8 {
		if x := binary.LittleEndian.Uint64(a[i:]) ^ binary.LittleEndian.Uint64(b[i:]); x != 0 {
			return i + bits.TrailingZeros64(x)/8
		}
	}
	for i < n && a[i] == b[i] {
		i++
	}
	return i
}

type command struct {
	ins, copy uint32 // copy 0: the final literals, no copy
	dist      uint32
}

type prefixScratch struct {
	dictTab  []uint32
	head     []int32
	prev     []int32
	cmds     []command
	huff     huffScratch
	litHist  [256]uint32
	cmdHist  [704]uint32
	distHist [64]uint32
	litDepth [256]uint8
	cmdDepth [704]uint8
	dstDepth [64]uint8
	litCode  [256]uint16
	cmdCode  [704]uint16
	dstCode  [64]uint16
}

var prefixPool sync.Pool

// prefixPool holds scratch slices between encodes, but a single large body
// can inflate them to several MiB (dictTab indexes the dictionary, prev the
// lookback plus tail, cmds one entry per match). Drop any buffer past these
// caps before pooling so an idle or low-concurrency server does not keep
// ~12 MiB per P alive between GCs; small bodies keep their buffers.
const (
	maxPooledCmds = 64 << 10  // 12 B/entry: 768 KiB
	maxPooledPrev = 256 << 10 // 4 B/entry: 1 MiB
	maxPooledDict = 64 << 10  // 4 B/entry: 256 KiB
)

func (s *prefixScratch) shrink() {
	if cap(s.cmds) > maxPooledCmds {
		s.cmds = nil
	}
	if cap(s.prev) > maxPooledPrev {
		s.prev = nil
	}
	if cap(s.dictTab) > maxPooledDict {
		s.dictTab = nil
	}
}

// encodePrefixed appends to dst a brotli stream (lgwin 22) of body for a
// decoder holding the dictionary chunks as one compound dictionary, given
// that body[:k] equals the dictionary's first k bytes. It reports false,
// writing nothing, when distances to the dictionary's start would be
// uncodable or the bytes after the prefix exceed a meta-block.
func encodePrefixed(dst []byte, chunks [][]byte, body []byte, k int) ([]byte, bool) {
	v := newDictView(chunks)
	k = min(k, v.size, len(body))
	if v.size+maxBackward > maxDist || len(body)-k >= maxMetaBlock {
		return dst, false
	}
	s, _ := prefixPool.Get().(*prefixScratch)
	if s == nil {
		s = new(prefixScratch)
	}
	defer func() {
		s.shrink()
		prefixPool.Put(s)
	}()
	w := bitWriter{buf: dst}
	w.write(4, (lgwin-17)<<1|1) // WBITS
	ring := newDistRing()
	// Prefix bytes that cannot share the last meta-block get their own,
	// one copy each.
	p := 0
	for p < k && len(body)-p > maxMetaBlock {
		n := min(k-p, maxMetaBlock)
		writeCopyBlock(&w, v, p, n, &ring)
		p += n
	}
	if k-p == 1 {
		k = p // copies are at least 2 bytes
	}
	if p < len(body) {
		s.writeLast(&w, v, body, p, k, ring)
	}
	w.write(2, 3) // ISLAST, ISLASTEMPTY
	w.align()
	return w.buf, true
}

// prefixDist is the distance from output position p to dictionary
// offset p.
func prefixDist(v *dictView, p int) uint32 { return uint32(min(p, maxBackward) + v.size - p) }

// writeCopyBlock writes a meta-block copying dictionary[p:p+n] to output
// position p: one command, each prefix code a single symbol.
func writeCopyBlock(w *bitWriter, v *dictView, p, n int, ring *distRing) {
	d := prefixDist(v, p)
	metaHeader(w, n, false)
	blockHeader(w)
	cc, ccBits, ccExtra := copyCode(uint32(n))
	dc, dBits, dExtra := distCode(d)
	w.write(2, 1) // one literal symbol, never used
	w.write(2, 0)
	w.write(8, 0)
	w.write(2, 1) // one command symbol
	w.write(2, 0)
	w.write(10, uint64(commandCode(0, cc, false)))
	w.write(2, 1) // one distance symbol
	w.write(2, 0)
	w.write(6, uint64(dc))
	w.write(ccBits, uint64(ccExtra))
	w.write(dBits, uint64(dExtra))
	ring.push(d)
}

// metaHeader starts a meta-block of n bytes that is not the last.
func metaHeader(w *bitWriter, n int, uncompressed bool) {
	nibbles := uint(4)
	for n-1 >= 1<<(4*nibbles) {
		nibbles++
	}
	w.write(1, 0) // ISLAST
	w.write(2, uint64(nibbles-4))
	w.write(4*nibbles, uint64(n-1))
	if uncompressed {
		w.write(1, 1)
	} else {
		w.write(1, 0)
	}
}

// blockHeader writes one block type per category, NPOSTFIX = NDIRECT =
// 0, and one literal and one distance tree, so no context map.
func blockHeader(w *bitWriter) {
	w.write(3, 0) // NBLTYPESL, NBLTYPESI, NBLTYPESD = 1
	w.write(6, 0) // NPOSTFIX, NDIRECT
	w.write(2, 0) // literal context mode (irrelevant with one tree)
	w.write(2, 0) // NTREESL, NTREESD = 1
}

// writeLast writes body[p:] as one meta-block: a copy of
// dictionary[p:k], then body[k:] compressed. One meta-block lets the
// decoder size its ring buffer once. An incompressible tail is stored.
func (s *prefixScratch) writeLast(w *bitWriter, v *dictView, body []byte, p, k int, ring distRing) {
	after := ring
	cmds := s.cmds[:0]
	if k > p {
		d := prefixDist(v, p)
		cmds = append(cmds, command{0, uint32(k - p), d})
		after.use(d)
	}
	cmds = s.parse(v, body, k, after, cmds)
	clear(s.litHist[:])
	clear(s.cmdHist[:])
	clear(s.distHist[:])
	pos := p
	r := ring
	for _, c := range cmds {
		for _, b := range body[pos : pos+int(c.ins)] {
			s.litHist[b]++
		}
		pos += int(c.ins + c.copy)
		cmd, dsym, _, _ := codes(c, &r)
		s.cmdHist[cmd]++
		if dsym >= 0 {
			s.distHist[dsym]++
		}
	}
	saved := *w
	metaHeader(w, len(body)-p, false)
	blockHeader(w)
	lit := prefixCode{s.litDepth[:], s.litCode[:]}
	cmd := prefixCode{s.cmdDepth[:], s.cmdCode[:]}
	dst := prefixCode{s.dstDepth[:], s.dstCode[:]}
	writePrefixCode(w, s.litHist[:], 8, &lit, &s.huff)
	writePrefixCode(w, s.cmdHist[:], 10, &cmd, &s.huff)
	writePrefixCode(w, s.distHist[:], 6, &dst, &s.huff)
	pos = p
	r = ring
	for _, c := range cmds {
		sym, dsym, dBits, dExtra := codes(c, &r)
		cmd.put(w, sym)
		_, iBits, iExtra := insCode(c.ins)
		w.write(iBits, uint64(iExtra))
		if c.copy > 0 {
			_, cBits, cExtra := copyCode(c.copy)
			w.write(cBits, uint64(cExtra))
		}
		for _, b := range body[pos : pos+int(c.ins)] {
			lit.put(w, int(b))
		}
		pos += int(c.ins + c.copy)
		if dsym >= 0 {
			dst.put(w, dsym)
			w.write(dBits, uint64(dExtra))
		}
	}
	if tail := body[k:]; len(tail) > 0 && (w.bitLen()-saved.bitLen())/8 > len(tail)+16 {
		w.buf = w.buf[:len(saved.buf)]
		w.acc, w.nacc = saved.acc, saved.nacc
		if k > p {
			writeCopyBlock(w, v, p, k-p, &ring)
		}
		metaHeader(w, len(tail), true)
		w.align()
		w.buf = append(w.buf, tail...)
	}
}

// distRing is the decoder's ring of the last four distances: distance
// codes 0-3 name its entries, and every distance but code 0's is pushed.
type distRing struct {
	d [4]uint32
	i uint32
}

func newDistRing() distRing { return distRing{d: [4]uint32{16, 15, 11, 4}} }

// back returns the distance j places before the last one.
func (r *distRing) back(j int) uint32 { return r.d[(r.i-1-uint32(j))&3] }

func (r *distRing) push(d uint32) {
	r.d[r.i&3] = d
	r.i++
}

// use updates r for a copy at distance d.
func (r *distRing) use(d uint32) {
	if d != r.back(0) {
		r.push(d)
	}
}

// codes returns c's command symbol and, if the decoder reads one, its
// distance symbol and extra bits (else dsym is -1), updating ring.
func codes(c command, ring *distRing) (cmd, dsym int, dBits uint, dExtra uint32) {
	ic, _, _ := insCode(c.ins)
	if c.copy == 0 {
		// The meta-block ends after the literals: the copy length is read
		// but nothing else, so copy code 0 and an implicit distance.
		return int(commandCode(ic, 0, true)), -1, 0, 0
	}
	cc, _, _ := copyCode(c.copy)
	short := -1
	for j := range 4 {
		if ring.back(j) == c.dist {
			short = j
			break
		}
	}
	ring.use(c.dist)
	cmd = int(commandCode(ic, cc, short == 0))
	switch {
	case cmd < 128:
		return cmd, -1, 0, 0
	case short >= 0:
		return cmd, short, 0, 0
	}
	code, nb, extra := distCode(c.dist)
	return cmd, int(code), nb, extra
}

// insCode and copyCode map lengths to their RFC 7932 section 5 codes.
func insCode(n uint32) (code uint32, nbits uint, extra uint32) {
	base := [24]uint32{0, 1, 2, 3, 4, 5, 6, 8, 10, 14, 18, 26, 34, 50, 66, 98, 130, 194, 322, 578, 1090, 2114, 6210, 22594}
	nb := [24]uint8{0, 0, 0, 0, 0, 0, 1, 1, 2, 2, 3, 3, 4, 4, 5, 5, 6, 7, 8, 9, 10, 12, 14, 24}
	code = 23
	for base[code] > n {
		code--
	}
	return code, uint(nb[code]), n - base[code]
}

func copyCode(n uint32) (code uint32, nbits uint, extra uint32) {
	base := [24]uint32{2, 3, 4, 5, 6, 7, 8, 9, 10, 12, 14, 18, 22, 30, 38, 54, 70, 102, 134, 198, 326, 582, 1094, 2118}
	nb := [24]uint8{0, 0, 0, 0, 0, 0, 0, 0, 1, 1, 2, 2, 3, 3, 4, 4, 5, 5, 6, 7, 8, 9, 10, 24}
	code = 23
	for base[code] > n {
		code--
	}
	return code, uint(nb[code]), n - base[code]
}

// commandCode combines insert and copy codes; reuse selects the cells
// whose distance is implicitly the last one, where they exist.
func commandCode(ic, cc uint32, reuse bool) uint32 {
	if reuse && ic < 8 && cc < 16 {
		if cc < 8 {
			return ic<<3 | cc
		}
		return 64 | ic<<3 | cc&7
	}
	base := [3][3]uint32{{128, 192, 384}, {256, 320, 512}, {448, 576, 640}}[ic>>3][cc>>3]
	return base | (ic&7)<<3 | cc&7
}

// distCode codes a distance with NPOSTFIX = NDIRECT = 0 (RFC 7932 4).
func distCode(d uint32) (code uint32, nbits uint, extra uint32) {
	x := d + 3
	nb := uint(bits.Len32(x)) - 2
	prefix := x >> nb & 1
	return 16 + 2*(uint32(nb)-1) + prefix, nb, x - (2+prefix)<<nb
}
