package brotli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	brrr "github.com/molecule-man/go-brrr"

	"charm.land/fantasy/v2/transport"
)

// random returns n incompressible bytes.
func random(n int, seed uint64) []byte {
	var key [32]byte
	key[0], key[1] = byte(seed), byte(seed>>8)
	b := make([]byte, n)
	rand.NewChaCha8(key).Read(b)
	return b
}

// ackOf is the 2xx response of a server that stored body.
func ackOf(body []byte, params string) *http.Response {
	sum := sha256.Sum256(body)
	return &http.Response{StatusCode: 200, Header: http.Header{HeaderStored: {sfBytes(sum[:]) + params}}}
}

// send runs one request through dc and has the server store it.
func send(dc *DictCompressor, body []byte, params string) (encoding string) {
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	_, enc, _ := dc.Compress(req, body)
	req.Header.Set("Content-Encoding", enc)
	dc.Observe(req, body, ackOf(body, params))
	return enc
}

// TestNoAckWhenStoreRefuses: a body the store does not keep is not
// acknowledged, or the client would send dcb against nothing.
func TestNoAckWhenStoreRefuses(t *testing.T) {
	store := NewMemoryStore(1<<20, time.Minute)
	store.MaxScopeBytes = 1 << 10
	h := DecodeRequests(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), store, Options{Scope: testScope})
	rec := rawPost(t, h, "", bytes.Repeat([]byte("x"), 40<<10), http.Header{HeaderStore: {"?1"}})
	if rec.Code != 200 {
		t.Fatal(rec.Code)
	}
	if n, _ := store.Held(); n != 0 {
		t.Fatalf("over-quota body stored: %d entries", n)
	}
	if got := rec.Header().Get(HeaderStored); got != "" {
		t.Fatalf("acknowledged a body the store refused: %q", got)
	}
}

// TestMissForgetsOnlyThatDictionary: one missed dictionary costs one plain
// br resend, not every other conversation's dictionary.
func TestMissForgetsOnlyThatDictionary(t *testing.T) {
	shared := patterned(64<<10, 16, 1) // the system prompt both conversations send
	a := append(bytes.Clone(shared), patterned(64<<10, 16, 2)...)
	b := append(bytes.Clone(shared), patterned(64<<10, 16, 3)...)
	dc := &DictCompressor{}
	send(dc, a, "")
	send(dc, b, "")
	if n, _ := dc.Held(); n != 2 {
		t.Fatalf("held %d", n)
	}
	nextA := append(bytes.Clone(a), "more a"...)
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	if _, enc, _ := dc.Compress(req, nextA); enc != "dcb" {
		t.Fatalf("got %s", enc)
	}
	req.Header.Set("Content-Encoding", "dcb")
	miss := &http.Response{StatusCode: 400, Header: http.Header{HeaderUnavailable: {"?1"}}}
	if !dc.Observe(req, nextA, miss) {
		t.Fatal("no resend asked for")
	}
	if n, _ := dc.Held(); n != 1 {
		t.Fatalf("one miss left %d dictionaries, want the other conversation's", n)
	}
	// The resend must not gamble on another dictionary the server may
	// have lost too: a second miss would drop to an uncompressed body.
	if _, enc, _ := dc.Compress(httptest.NewRequest(http.MethodPost, "/", nil), nextA); enc != "br" {
		t.Fatalf("resend after a miss used %s", enc)
	}
	if _, enc, _ := dc.Compress(httptest.NewRequest(http.MethodPost, "/", nil), append(bytes.Clone(b), "more b"...)); enc != "dcb" {
		t.Fatalf("the other conversation lost its dictionary: %s", enc)
	}
}

// TestMissAfterRestartResendsBr: after a server restart, each conversation
// sends br after its miss, never an uncompressed body.
func TestMissAfterRestartResendsBr(t *testing.T) {
	var log wireLog
	srv := echoServer(t, &log, nil)
	c := &transport.Client{BaseURL: srv.URL, Compress: &DictCompressor{}}
	files := corpus(t, 1<<20)
	a, b := newConversation("a", files), newConversation("b", files[7:])
	for range 3 {
		post(t, c, a.step())
		post(t, c, b.step())
	}
	log.restart()
	for range 3 {
		post(t, c, a.step())
		post(t, c, b.step())
	}
	for _, r := range log.last(8) {
		if r.encoding == "" {
			t.Fatalf("an uncompressed body after a restart: %+v", log.last(8))
		}
	}
}

// TestSlowPrepareDoesNotBlock: preparing one conversation's dictionary must
// not stall Compress or Observe for any other.
func TestSlowPrepareDoesNotBlock(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	real := prepareDictionary
	prepareDictionary = func(b []byte) (*brrr.PreparedDictionary, error) {
		if first.CompareAndSwap(false, true) {
			close(entered)
			<-release
		}
		return real(b)
	}
	t.Cleanup(func() { prepareDictionary = real })

	a := random(3<<20, 4)
	other := random(64<<10, 5)
	dc := &DictCompressor{}
	send(dc, a, "")
	slow := dc.entries[0]
	prepared := make(chan struct{})
	go func() {
		defer close(prepared)
		slow.prepare()
	}()
	<-entered

	done := make(chan struct{})
	go func() {
		defer close(done)
		// Remembering a's next step reuses a's chunks while they are
		// still being prepared.
		child := append(bytes.Clone(a), "next"...)
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		sum := sha256.Sum256(a)
		req.Header.Set(HeaderAvailable, sfBytes(sum[:]))
		childSum := sha256.Sum256(child)
		req.Header.Set(HeaderDigest, "sha-256="+sfBytes(childSum[:]))
		dc.Observe(req, child, ackOf(child, ""))
	}()
	compressed := make(chan struct{})
	go func() {
		defer close(compressed)
		time.Sleep(50 * time.Millisecond) // let Observe get going
		dc.Compress(httptest.NewRequest(http.MethodPost, "/", nil), other)
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for name, ch := range map[string]chan struct{}{"Observe": done, "Compress": compressed} {
		select {
		case <-ch:
		case <-ctx.Done():
			t.Errorf("%s blocked behind a slow prepare", name)
		}
	}
	close(release)
	<-done
	<-compressed
	<-prepared
}

func heapAlloc() int64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return int64(m.HeapAlloc)
}

// TestEvictedParentIsFreed: a dictionary that shares chunks with an evicted
// one must not keep the whole evicted body alive.
func TestEvictedParentIsFreed(t *testing.T) {
	dc := &DictCompressor{MaxEntries: 1}
	before := heapAlloc()
	func() {
		parent := random(12<<20, 6)
		parentSum := sha256.Sum256(parent)
		dc.remember(parent, parentSum, time.Minute, [32]byte{})
		child := append(bytes.Clone(parent[:chunkSize+10]), random(64<<10, 7)...)
		dc.remember(child, sha256.Sum256(child), time.Minute, parentSum)
	}()
	grown := heapAlloc() - before
	n, charged := dc.Held()
	if n != 1 {
		t.Fatalf("held %d", n)
	}
	if grown > 4<<20 {
		t.Fatalf("retaining %d KiB for a body charged %d KiB", grown>>10, charged>>10)
	}
	runtime.KeepAlive(dc)
}

// TestExpiredEntriesArePruned: expired bodies are dropped, not merely
// skipped, so they stop holding memory and crowding out live ones.
func TestExpiredEntriesArePruned(t *testing.T) {
	now := time.Unix(0, 0)
	dc := &DictCompressor{MaxEntries: 2, now: func() time.Time { return now }}
	old1, old2 := random(64<<10, 8), random(64<<10, 9)
	send(dc, old1, ";ttl=60")
	send(dc, old2, ";ttl=60")
	now = now.Add(time.Hour)
	dc.Compress(httptest.NewRequest(http.MethodPost, "/", nil), random(64<<10, 10))
	if n, b := dc.Held(); n != 0 || b != 0 {
		t.Fatalf("Compress left %d expired entries, %d bytes", n, b)
	}
	// Remembering prunes too, so the live entry survives MaxEntries.
	live := random(64<<10, 11)
	send(dc, live, ";ttl=3600")
	send(dc, old1, ";ttl=60")
	now = now.Add(2 * time.Minute)
	dc.remember(old2, sha256.Sum256(old2), time.Hour, [32]byte{})
	if _, enc, _ := dc.Compress(httptest.NewRequest(http.MethodPost, "/", nil), append(bytes.Clone(live), 'x')); enc != "dcb" {
		t.Fatalf("an expired entry crowded out a live one: %s", enc)
	}
}
