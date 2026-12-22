package brotli

import (
	"bytes"
	"crypto/sha256"
	"net/http"
	"slices"
	"sync"
	"time"

	brrr "github.com/molecule-man/go-brrr"
)

const (
	defaultMaxEntries = 8
	defaultMaxBytes   = 128 << 20
	defaultMinShared  = 32 << 10
	// chunkSize splits dictionaries into compound chunks so the chunks a
	// conversation shares with its previous step keep their hash tables:
	// preparing one 16 MiB dictionary takes ~250 ms, one 1 MiB chunk ~5 ms.
	chunkSize = 1 << 20
	// maxChunks is brotli's compound dictionary limit; the last chunk takes
	// whatever is left.
	maxChunks = 15
	// supersedeTail is how far before its end a previous step may differ
	// from the next one and still count as superseded.
	supersedeTail = 256
	// costPer10 is memory per 10 body bytes once prepared: the body plus
	// hash tables measured at 2.3x for 1 MiB chunks.
	costPer10 = 33
	// maxMissed bounds the bodies awaiting their plain resend, should
	// resends never come (a canceled request).
	maxMissed = 64
)

// DictCompressor sends each body as a delta against an earlier body the
// server acknowledged (see the package doc), falling back to plain br. It
// keeps the last MaxEntries acknowledged bodies, and picks the one sharing
// the longest prefix with the new body, so concurrent conversations on one
// client each find their own previous step. The zero value is ready and
// safe for concurrent use; set fields before first use.
type DictCompressor struct {
	// MaxEntries bounds remembered bodies; 0 means 8.
	MaxEntries int
	// MaxBytes bounds memory held for bodies and their prepared hash
	// tables (about 3.3x the body); 0 means 128 MiB.
	MaxBytes int64
	// MinShared is the shortest common prefix worth a dictionary, and the
	// smallest body offered as one; 0 means 32 KiB. A new conversation may
	// borrow another's body for the shared system prompt and tools.
	MinShared int

	mu      sync.Mutex
	entries []*entry // least recently used first
	bytes   int64
	// missed holds the bodies whose dictionary the server no longer had;
	// their resend goes without one.
	missed map[[sha256.Size]byte]struct{}
	now    func() time.Time
}

type entry struct {
	hash    [sha256.Size]byte
	size    int
	expires time.Time
	chunks  [][]byte
	dicts   []*lazyDict // one per chunk, shared along with it
}

// lazyDict is one chunk's hash tables, built on first use. It has its own
// lock so that preparing, which is slow, never happens under, nor is
// waited for under, DictCompressor.mu.
type lazyDict struct {
	mu   sync.Mutex
	dict *brrr.PreparedDictionary
}

func (l *lazyDict) get(chunk []byte) (*brrr.PreparedDictionary, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.dict == nil {
		d, err := prepareDictionary(chunk)
		if err != nil {
			return nil, err
		}
		l.dict = d
	}
	return l.dict, nil
}

// prepareDictionary builds a chunk's hash tables; tests slow it down.
var prepareDictionary = brrr.PrepareDictionary

func (e *entry) cost() int64 { return int64(e.size) * costPer10 / 10 }

func (c *DictCompressor) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// Compress implements transport.Compressor: dcb against the dictionary
// sharing the longest prefix with body when that is smaller, else br.
func (c *DictCompressor) Compress(req *http.Request, body []byte) ([]byte, string, bool) {
	if len(body) < c.minShared() {
		return compressBr(body)
	}
	sum := sha256.Sum256(body)
	req.Header.Set(HeaderStore, "?1")
	req.Header.Set(HeaderDigest, "sha-256="+sfBytes(sum[:]))
	if !c.takeMissed(sum) {
		if e, k := c.pick(body); e != nil {
			if out, err := e.encode(body, k); err == nil && len(out) < len(body) {
				req.Header.Set(HeaderAvailable, sfBytes(e.hash[:]))
				return out, "dcb", true
			}
		}
	}
	return compressBr(body)
}

// Observe remembers acknowledged bodies and handles the miss signal.
func (c *DictCompressor) Observe(req *http.Request, body []byte, resp *http.Response) bool {
	if req.Header.Get("Content-Encoding") == "dcb" && resp.StatusCode == http.StatusBadRequest &&
		resp.Header.Get(HeaderUnavailable) == "?1" {
		// The server no longer holds this dictionary (evicted, restarted,
		// another replica). Other conversations' may well be there still,
		// so forget only this one and resend without any.
		h, _, _ := parseSFHash(req.Header.Get(HeaderAvailable))
		c.miss(h, sha256.Sum256(body))
		return true
	}
	if resp.StatusCode/100 != 2 {
		return false
	}
	ack := resp.Header.Get(HeaderStored)
	if ack == "" {
		return false
	}
	hash, ttl, err := parseSFHash(ack)
	sent, ok := parseDigest(req.Header.Get(HeaderDigest))
	if err != nil || !ok || hash != sent {
		return false
	}
	var parent [sha256.Size]byte
	if v := req.Header.Get(HeaderAvailable); v != "" {
		parent, _, _ = parseSFHash(v)
	}
	c.remember(body, hash, ttl, parent)
	return false
}

func (c *DictCompressor) minShared() int {
	if c.MinShared > 0 {
		return c.MinShared
	}
	return defaultMinShared
}

// pick returns the live entry sharing the longest prefix with body, if it
// is long enough to beat plain br, and the prefix's length.
func (c *DictCompressor) pick(body []byte) (*entry, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.prune(c.clock())
	var best *entry
	bestN := 0
	for _, e := range c.entries {
		if n := commonPrefix(e.chunks, body); n > bestN {
			best, bestN = e, n
		}
	}
	if bestN < c.minShared() {
		return nil, 0
	}
	c.touch(best)
	return best, bestN
}

// remember stores a copy of body, reusing the chunks (and prepared hash
// tables) it shares with the dictionary it was sent against. That
// dictionary is dropped when body extends all but its tail (the closing
// brackets, a moved cache marker): it is the same conversation's previous
// step, not another conversation lent for its system prompt. Anything
// else is left to LRU eviction.
func (c *DictCompressor) remember(body []byte, hash [sha256.Size]byte, ttl time.Duration, parentHash [sha256.Size]byte) {
	if ttl <= 0 {
		ttl = defaultTTL
	}
	maxEntries, maxBytes := c.MaxEntries, c.MaxBytes
	if maxEntries <= 0 {
		maxEntries = defaultMaxEntries
	}
	if maxBytes <= 0 {
		maxBytes = defaultMaxBytes
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	// Expire a little early so a dictionary is never used just as the
	// server drops it.
	now := c.clock()
	expires := now.Add(ttl - ttl/10)
	var parent *entry
	for _, e := range c.entries {
		if e.hash == hash {
			e.expires = expires
			c.touch(e)
			return
		}
		if e.hash == parentHash {
			parent = e
		}
	}
	c.prune(now)
	e := &entry{hash: hash, size: len(body), expires: expires}
	if e.cost() > maxBytes {
		return
	}
	shared := 0
	if parent != nil {
		shared = commonPrefix(parent.chunks, body)
	}
	n := min((len(body)+chunkSize-1)/chunkSize, maxChunks)
	e.chunks = make([][]byte, n)
	e.dicts = make([]*lazyDict, n)
	reused := 0
	for k := range n - 1 {
		if parent == nil || (k+1)*chunkSize > shared || k >= len(parent.chunks)-1 {
			break
		}
		e.chunks[k], e.dicts[k] = parent.chunks[k], parent.dicts[k]
		reused = k + 1
	}
	// Each chunk is its own allocation: a chunk a later body reuses must
	// not keep the rest of this one alive once it is evicted.
	for k := reused; k < n; k++ {
		end := len(body)
		if k < n-1 {
			end = min(end, (k+1)*chunkSize)
		}
		e.chunks[k] = bytes.Clone(body[k*chunkSize : end])
		e.dicts[k] = new(lazyDict)
	}
	if parent != nil && shared >= parent.size-supersedeTail {
		c.remove(parent)
	}
	c.entries = append(c.entries, e)
	c.bytes += e.cost()
	for len(c.entries) > maxEntries || c.bytes > maxBytes {
		c.remove(c.entries[0])
	}
}

func (c *DictCompressor) touch(e *entry) {
	if i := slices.Index(c.entries, e); i >= 0 {
		c.entries = append(slices.Delete(c.entries, i, i+1), e)
	}
}

func (c *DictCompressor) remove(e *entry) {
	if i := slices.Index(c.entries, e); i >= 0 {
		c.entries = slices.Delete(c.entries, i, i+1)
		c.bytes -= e.cost()
	}
}

// prune drops expired entries so their memory is freed. c.mu is held.
func (c *DictCompressor) prune(now time.Time) {
	c.entries = slices.DeleteFunc(c.entries, func(e *entry) bool {
		if !now.After(e.expires) {
			return false
		}
		c.bytes -= e.cost()
		return true
	})
}

// miss forgets the dictionary the server does not have and notes that
// body's resend must not use another.
func (c *DictCompressor) miss(dict, body [sha256.Size]byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if i := slices.IndexFunc(c.entries, func(e *entry) bool { return e.hash == dict }); i >= 0 {
		c.remove(c.entries[i])
	}
	if c.missed == nil || len(c.missed) >= maxMissed {
		c.missed = map[[sha256.Size]byte]struct{}{}
	}
	c.missed[body] = struct{}{}
}

// takeMissed reports, once, that body is being resent after a miss.
func (c *DictCompressor) takeMissed(body [sha256.Size]byte) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.missed[body]
	delete(c.missed, body)
	return ok
}

// Held reports the bodies remembered and the bytes charged for them.
func (c *DictCompressor) Held() (entries int, bytes int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries), c.bytes
}

// encode writes body, whose first k bytes are e's, as a dcb stream
// against e.
func (e *entry) encode(body []byte, k int) ([]byte, error) {
	if usePrefixPath(k, len(body)) {
		out := make([]byte, 0, dcbHeaderLen+min(len(body)-k, 64<<10)+64)
		out = append(append(out, dcbMagic...), e.hash[:]...)
		if out, ok := encodePrefixed(out, e.chunks, body, k); ok {
			return out, nil
		}
	}
	return e.encodeBrrr(body)
}

// encodeBrrr has go-brrr compress all of body against e's chunks.
func (e *entry) encodeBrrr(body []byte) ([]byte, error) {
	dicts, err := e.prepare()
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	buf.Grow(dcbHeaderLen + 64<<10)
	buf.WriteString(dcbMagic)
	buf.Write(e.hash[:])
	w, err := brrr.NewWriterOptions(&buf, dictLevel, brrr.WriterOptions{LGWin: lgwin, Dictionaries: dicts, SizeHint: uint(len(body))})
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(body); err != nil {
		_ = w.Close() // the write error is the one to report
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// prepare builds the hash tables of chunks that have none yet.
func (e *entry) prepare() ([]*brrr.PreparedDictionary, error) {
	out := make([]*brrr.PreparedDictionary, len(e.dicts))
	for k, l := range e.dicts {
		d, err := l.get(e.chunks[k])
		if err != nil {
			return nil, err
		}
		out[k] = d
	}
	return out, nil
}

// commonPrefix is the length of the common prefix of b and the
// concatenation of chunks.
func commonPrefix(chunks [][]byte, b []byte) int {
	n := 0
	for _, c := range chunks {
		m := min(len(c), len(b)-n)
		if bytes.Equal(c[:m], b[n:n+m]) {
			n += m
			if m < len(c) {
				return n
			}
			continue
		}
		// Narrow down in 64-byte steps so the byte loop stays short.
		c, d := c[:m], b[n:n+m]
		for len(c) > 64 && bytes.Equal(c[:64], d[:64]) {
			c, d, n = c[64:], d[64:], n+64
		}
		for i := range c {
			if c[i] != d[i] {
				return n + i
			}
		}
		return n + len(c)
	}
	return n
}
