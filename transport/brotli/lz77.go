package brotli

import (
	"encoding/binary"
	"math/bits"
)

// match is a copy candidate: body[start:start+n] from distance dist.
type match struct {
	start, n int
	dist     uint32
	score    int
}

// parse appends commands for body[k:] to cmds. Copies come from the
// dictionary (sparse index), from the four recent distances, or from the
// output through hash chains over body[k-lookback:]; scores follow C
// brotli's (135 per byte, 30 per distance bit).
func (s *prefixScratch) parse(v *dictView, body []byte, k int, ring distRing, cmds []command) []command {
	n := len(body)
	base := max(0, k-lookback)
	head := resize(s.head, 1<<localBits)
	prev := resize(s.prev, n-base)
	s.head, s.prev = head, prev
	tab, shift := s.indexDict(v)
	ins := base // positions below ins are in the chains
	insert := func(to int) {
		for ; ins < to && ins+4 <= n; ins++ {
			h := hash4(body[ins:])
			prev[ins-base] = head[h]
			head[h] = int32(ins - base + 1)
		}
	}

	find := func(i, lit, depth int) match {
		best := match{score: -1}
		limit := body[i:]
		maxD := min(i, maxBackward)
		// Recent distances cost no extra bits; C brotli's scores.
		for j := range 4 {
			d := int(ring.back(j))
			m := 0
			if d <= maxD {
				m = commonLen(body[i-d:], limit)
			} else if c := v.size - (d - maxD); c >= 0 {
				m = v.matchLen(c, limit)
			}
			sc := 1920 + 15 + 135*m
			if j > 0 {
				sc -= 39 + (0x1CA10>>(j&0xE))&0xE
			}
			if m >= minLocal && sc > best.score {
				best = match{i, m, uint32(d), sc}
			}
		}
		for j := int(head[hash4(limit)]) - 1; j >= 0 && depth > 0 && best.n < niceLen; j, depth = int(prev[j])-1, depth-1 {
			src := base + j
			d := i - src
			if d > maxBackward {
				break
			}
			if best.n >= len(limit) || body[src+best.n] != limit[best.n] {
				continue
			}
			m := commonLen(body[src:], limit)
			if sc := 1920 + 135*m - 30*bits.Len(uint(d)); m >= minLocal && sc > best.score {
				best = match{i, m, uint32(d), sc}
			}
		}
		if tab != nil && len(limit) >= 8 {
			c := int(tab[binary.LittleEndian.Uint64(limit)*hashMul64>>shift]) - 1
			if c >= 0 {
				if m := v.matchLen(c, limit); m >= 8 {
					start := i
					for start > lit && c > 0 && v.tail(c - 1)[0] == body[start-1] {
						start, c, m = start-1, c-1, m+1
					}
					d := min(start, maxBackward) + v.size - c
					if sc := 1920 + 135*m - 30*bits.Len(uint(d)); m >= minDict && sc > best.score {
						best = match{start, m, uint32(d), sc}
					}
				}
			}
		}
		return best
	}

	lit := k
	for i := k; i+4 <= n; {
		insert(i)
		m := find(i, lit, chainDepth)
		if m.score < 0 {
			// Long runs without a copy look incompressible: probe less
			// often, as C brotli does.
			switch {
			case i-lit > 320:
				i += 4
			case i-lit > 64:
				i += 2
			default:
				i++
			}
			continue
		}
		// Lazy: a better match one byte later wins over this one.
		for m.n < lazyMax && m.start+m.n < n && i+5 <= n {
			insert(i + 1)
			depth := chainDepth
			if m.n >= goodLen {
				depth /= 4
			}
			next := find(i+1, lit, depth)
			if next.score <= m.score+175 {
				break
			}
			i, m = i+1, next
		}
		cmds = append(cmds, command{uint32(m.start - lit), uint32(m.n), m.dist})
		ring.use(m.dist)
		i = m.start + m.n
		lit = i
		if m.n > storeMax {
			ins = max(ins, i-16)
		}
	}
	if lit < n {
		cmds = append(cmds, command{ins: uint32(n - lit)})
	}
	s.cmds = cmds
	return cmds
}

const (
	hashMul32 = 0x1E35A7BD
	hashMul64 = 0x9E3779B97F4A7C15
)

func hash4(b []byte) uint32 {
	return binary.LittleEndian.Uint32(b) * hashMul32 >> (32 - localBits)
}

// indexDict maps hashes of 8 bytes at every dictStride-th dictionary
// position to the latest such position, plus one. The caller shifts a
// 64-bit hash right by shift to index it.
func (s *prefixScratch) indexDict(v *dictView) ([]uint32, uint) {
	if v.size < 8 {
		return nil, 0
	}
	tb := max(10, min(20, bits.Len(uint(v.size/dictStride))))
	tab := resize(s.dictTab, 1<<tb)
	s.dictTab = tab
	shift := uint(64 - tb)
	for ci, ch := range v.chunks {
		off := v.off[ci]
		for o := (off+dictStride-1)/dictStride*dictStride - off; o+8 <= len(ch); o += dictStride {
			tab[binary.LittleEndian.Uint64(ch[o:])*hashMul64>>shift] = uint32(off + o + 1)
		}
	}
	return tab, shift
}
