package brotli

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"

	brrr "github.com/molecule-man/go-brrr"
)

// stallReader serves first, then signals on stalled that the handler has
// asked for more, and blocks that read until release closes.
type stallReader struct {
	first   []byte
	stalled chan struct{}
	release chan struct{}
	once    sync.Once
}

func (r *stallReader) Read(p []byte) (int, error) {
	if len(r.first) > 0 {
		n := copy(p, r.first)
		r.first = r.first[n:]
		return n, nil
	}
	r.once.Do(func() { close(r.stalled) })
	<-r.release
	return 0, io.ErrUnexpectedEOF
}

// allocatedWhileStalled sends hdr+first through h with a body that then
// stalls, and reports bytes allocated by the time the handler has read
// all of first and is waiting for more. The handler itself reports that,
// so there is no guess at how long it takes.
func allocatedWhileStalled(t *testing.T, h http.Handler, enc string, claimed int64, first []byte, hdr http.Header) uint64 {
	t.Helper()
	body := &stallReader{first: first, stalled: make(chan struct{}), release: make(chan struct{})}
	req := httptest.NewRequest(http.MethodPost, "/", body)
	req.ContentLength = claimed
	req.Header.Set("Content-Encoding", enc)
	for k, v := range hdr {
		req.Header[k] = v
	}
	done := make(chan struct{})
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	go func() {
		defer close(done)
		h.ServeHTTP(httptest.NewRecorder(), req)
	}()
	select {
	case <-body.stalled:
	case <-done: // the handler gave up on its own, which allocates no more
	}
	runtime.ReadMemStats(&after)
	close(body.release)
	<-done
	return after.TotalAlloc - before.TotalAlloc
}

func TestNoSpeculativeAllocation(t *testing.T) {
	store := NewMemoryStore(1<<30, 0)
	dict := bytes.Repeat([]byte(`{"role":"tool","content":"package main"},`), 400_000) // 16 MiB
	hash := sha256.Sum256(dict)
	store.Put(DictKey{Scope: "acct", Hash: hash}, dict)
	h := DecodeRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}), store, Options{Scope: testScope})
	keep := http.Header{HeaderStore: {"?1"}}
	for _, tc := range []struct {
		name  string
		enc   string
		first []byte
	}{
		{"identity claiming 1 TiB", "", []byte(`{"a":`)},
		{"gzip claiming 1 TiB", "gzip", []byte{0x1f, 0x8b, 8, 0, 0, 0, 0, 0, 0, 0xff}},
		{"dcb on a 16 MiB dictionary", "dcb", append([]byte(dcbMagic), hash[:]...)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := allocatedWhileStalled(t, h, tc.enc, 1<<40, tc.first, keep)
			// The brotli decoder's own state is bounded by its window, not
			// by any claim; the old code allocated 64 MiB or 16 MiB here.
			if got > 2<<20 {
				t.Fatalf("allocated %d KiB before any output", got>>10)
			}
		})
	}
}

func TestStoreChargesRetainedBytes(t *testing.T) {
	store := NewMemoryStore(1<<30, 0)
	h := DecodeRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}), store, Options{Scope: testScope})
	body := []byte(`{"messages":[]}`)
	// A tiny member padded with a 60 KiB header field and a huge claim.
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	zw.Extra = bytes.Repeat([]byte{0}, 60<<10)
	zw.Write(body)
	zw.Close()
	req := httptest.NewRequest(http.MethodPost, "/", &buf)
	req.ContentLength = 1 << 30
	req.Header.Set("Content-Encoding", "gzip")
	req.Header.Set(HeaderStore, "?1")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatal(rec.Code)
	}
	got, ok := store.Get(DictKey{Scope: "acct", Hash: sha256.Sum256(body)})
	if !ok || cap(got) != len(body) {
		t.Fatalf("stored cap %d for a %d byte body", cap(got), len(body))
	}
	if _, b := store.Held(); b != int64(len(body))+entryOverhead {
		t.Fatalf("charged %d bytes", b)
	}
}

func TestTrailingData(t *testing.T) {
	h := DecodeRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}), nil, Options{})
	body := bytes.Repeat([]byte("hello "), 1000)
	gz := func() []byte {
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		zw.Write(body)
		zw.Close()
		return buf.Bytes()
	}
	br, _ := brrr.Compress(body, 4)
	for _, tc := range []struct {
		name   string
		enc    string
		wire   []byte
		status int
	}{
		{"gzip", "gzip", gz(), 200},
		{"gzip second member", "gzip", append(gz(), gz()...), 400},
		{"gzip zero padding", "gzip", append(gz(), make([]byte, 1<<20)...), 400},
		{"br", "br", br, 200},
		{"br trailing garbage", "br", append(bytes.Clone(br), "junk"...), 400},
	} {
		if rec := rawPost(t, h, tc.enc, tc.wire, nil); rec.Code != tc.status {
			t.Errorf("%s: %d", tc.name, rec.Code)
		}
	}
}

func TestScope(t *testing.T) {
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("a store without Scope must panic")
			}
		}()
		DecodeRequests(http.NotFoundHandler(), NewMemoryStore(1, 0), Options{})
	}()

	store := NewMemoryStore(1<<30, 0)
	dict := bytes.Repeat([]byte(`{"role":"tool","content":"secret"},`), 2000)
	hash := sha256.Sum256(dict)
	store.Put(DictKey{Scope: "alice", Hash: hash}, dict)
	stored := false
	h := DecodeRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { stored = true }), store, Options{
		Scope: func(r *http.Request) string { return r.Header.Get("X-Account") },
	})
	wire := dcbBody(t, dict, append(bytes.Clone(dict), '!'), hash)
	unknown := sha256.Sum256([]byte("nobody"))
	miss := func(account string, h2 [32]byte) *httptest.ResponseRecorder {
		w := append(append([]byte(dcbMagic), h2[:]...), wire[dcbHeaderLen:]...)
		return rawPost(t, h, "dcb", w, http.Header{"X-Account": {account}})
	}
	if rec := miss("alice", hash); rec.Code != 200 {
		t.Fatalf("owner: %d", rec.Code)
	}
	ref := miss("bob", unknown)
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"other scope's hash": miss("bob", hash),
		"empty scope":        miss("", hash),
	} {
		if rec.Code != ref.Code || rec.Header().Get(HeaderUnavailable) != "?1" || rec.Body.String() != ref.Body.String() ||
			len(rec.Header()) != len(ref.Header()) {
			t.Errorf("%s: answer differs from a plain miss: %d %v %q", name, rec.Code, rec.Header(), rec.Body)
		}
	}

	// An empty scope stores and acknowledges nothing.
	stored = false
	body := bytes.Repeat([]byte("x"), 40<<10)
	rec := rawPost(t, h, "", body, http.Header{HeaderStore: {"?1"}})
	if !stored || rec.Header().Get(HeaderStored) != "" {
		t.Fatal("empty scope acknowledged a dictionary")
	}
	if n, _ := store.Held(); n != 1 {
		t.Fatalf("empty scope stored: %d entries", n)
	}
}

func TestBadDigest(t *testing.T) {
	h := DecodeRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}), nil, Options{})
	body := bytes.Repeat([]byte("hello "), 1000)
	br, _ := brrr.Compress(body, 4)
	sum := sha256.Sum256(body)
	for _, tc := range []struct {
		digest string
		status int
	}{
		{"sha-256=" + sfBytes(sum[:]), 200},
		{"sha-512=:AAAA:", 400},
		{"sha-256=not-a-byte-sequence", 400},
		{"sha-256=:" + strings.Repeat("A", 8) + ":", 400},
		{"garbage", 400},
	} {
		if rec := rawPost(t, h, "br", br, http.Header{HeaderDigest: {tc.digest}}); rec.Code != tc.status {
			t.Errorf("%q: %d", tc.digest, rec.Code)
		}
	}
}
