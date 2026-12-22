package brotli

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

var (
	emptyGzipHeader      = []byte{0x1f, 0x8b, 0x08, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0xff}
	emptyGzipStoredBlock = [5]byte{0x00, 0x00, 0x00, 0xff, 0xff}
)

// emptyGzipBlocks streams a valid gzip header followed by empty DEFLATE
// stored blocks that expand to nothing. Without a compressed-input cap,
// a huge stream is read in full while producing no decoded output.
type emptyGzipBlocks struct {
	header []byte
	block  int
	n      int64
	limit  int64
}

func (r *emptyGzipBlocks) Read(p []byte) (int, error) {
	if r.limit > 0 && r.n >= r.limit {
		return 0, io.EOF
	}
	written := 0
	for written < len(p) {
		if r.limit > 0 && r.n >= r.limit {
			break
		}
		if len(r.header) > 0 {
			c := copy(p[written:], r.header)
			r.header = r.header[c:]
			written += c
			r.n += int64(c)
			continue
		}
		p[written] = emptyGzipStoredBlock[r.block]
		r.block = (r.block + 1) % len(emptyGzipStoredBlock)
		written++
		r.n++
	}
	return written, nil
}

// TestDecodeRequestsCompressedInputCap: a stream that expands to nothing
// is rejected once the compressed input passes MaxBody+64 KiB, rather
// than reading hundreds of megabytes of empty gzip blocks.
func TestDecodeRequestsCompressedInputCap(t *testing.T) {
	const maxBody = 1 << 20
	h := DecodeRequests(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("handler ran for an oversized compressed body")
	}), nil, Options{MaxBody: maxBody})
	src := &emptyGzipBlocks{header: bytes.Clone(emptyGzipHeader), limit: 200 << 20}
	req := httptest.NewRequest(http.MethodPost, "/", src)
	req.Header.Set("Content-Encoding", "gzip")
	rec := httptest.NewRecorder()
	start := time.Now()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d (%q) after reading %d compressed bytes, want 413", rec.Code, rec.Body.String(), src.n)
	}
	if src.n > 2<<20 {
		t.Fatalf("read %d compressed bytes before rejecting, want cap near %d", src.n, maxBody+maxCompressedOverhead)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("rejecting the stream took %v", d)
	}
}

// TestMemoryStoreScopeQuota: one scope cannot evict every other scope's
// dictionaries; its own entries are evicted at its quota instead.
func TestMemoryStoreScopeQuota(t *testing.T) {
	hash := func(s string) [32]byte { return sha256.Sum256([]byte(s)) }

	// Default quota is maxBytes/4.
	const maxBytes = 1 << 20
	s := NewMemoryStore(maxBytes, 0)
	victimKey := DictKey{Scope: "victim", Hash: hash("victim")}
	s.Put(victimKey, bytes.Repeat([]byte("v"), 8<<10))
	// More than maxBytes in total from one tenant would evict the victim
	// under a global-only LRU.
	for i := range 9 {
		s.Put(DictKey{Scope: "attacker", Hash: hash(fmt.Sprintf("attacker-%d", i))},
			bytes.Repeat([]byte{byte('0' + i)}, 128<<10))
	}
	if _, ok := s.Get(victimKey); !ok {
		t.Fatal("one tenant's dictionaries evicted another tenant's")
	}
	attackerKept := 0
	for i := range 9 {
		if _, ok := s.Get(DictKey{Scope: "attacker", Hash: hash(fmt.Sprintf("attacker-%d", i))}); ok {
			attackerKept++
		}
	}
	if attackerKept == 0 || attackerKept > 2 {
		t.Fatalf("attacker scope kept %d entries, want it bounded by maxBytes/4", attackerKept)
	}
	if _, held := s.Held(); held > maxBytes {
		t.Fatalf("store holds %d bytes, over maxBytes %d", held, maxBytes)
	}

	// Explicit MaxScopeBytes applies to each scope.
	s2 := NewMemoryStore(1<<30, 0)
	s2.MaxScopeBytes = 512 << 10
	victim2 := DictKey{Scope: "b", Hash: hash("b")}
	s2.Put(victim2, bytes.Repeat([]byte("b"), 16<<10))
	for i := range 8 {
		s2.Put(DictKey{Scope: "a", Hash: hash(fmt.Sprintf("a-%d", i))}, bytes.Repeat([]byte("a"), 128<<10))
	}
	if _, ok := s2.Get(victim2); !ok {
		t.Fatal("MaxScopeBytes did not isolate scopes")
	}
	bigKey := DictKey{Scope: "a", Hash: hash("big")}
	s2.Put(bigKey, bytes.Repeat([]byte("x"), 600<<10))
	if _, ok := s2.Get(bigKey); ok {
		t.Fatal("entry above MaxScopeBytes was stored")
	}
}
