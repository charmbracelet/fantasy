package brotli

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	brrr "github.com/molecule-man/go-brrr"

	"charm.land/fantasy/v2/transport"
)

func TestConversationRoundTrip(t *testing.T) {
	var log wireLog
	srv := echoServer(t, &log, nil)
	dc := &DictCompressor{}
	c := &transport.Client{BaseURL: srv.URL, Compress: dc}
	conv := newConversation("a", corpus(t, 2<<20))
	var prev []byte
	for i := range 40 {
		body := conv.step()
		post(t, c, body)
		r := log.last(1)[0]
		want := "dcb"
		if i == 0 || len(body) < defaultMinShared {
			want = "br"
		}
		if r.encoding != want || r.status != 200 {
			t.Fatalf("step %d (%d bytes): %+v, want %s", i, len(body), r, want)
		}
		if want == "dcb" {
			h := sha256.Sum256(prev)
			if r.dict != sfBytes(h[:]) {
				t.Fatalf("step %d used a dictionary other than the previous body", i)
			}
			// The wire carries about the new tool result, brotli-compressed.
			delta, _ := brrr.Compress(body[len(prev)-2:], level)
			if r.wire > len(delta)+1024 {
				t.Fatalf("step %d: %d wire bytes for a delta br compresses to %d", i, r.wire, len(delta))
			}
		}
		// The adapter reuses its buffer; the remembered copy must not care.
		prev = bytes.Clone(body)
		clear(body)
	}
	if n, _ := dc.Held(); n != 1 {
		t.Fatalf("superseded dictionaries kept: %d entries", n)
	}
}

func TestInterleavedConversations(t *testing.T) {
	var log wireLog
	srv := echoServer(t, &log, nil)
	c := &transport.Client{BaseURL: srv.URL, Compress: &DictCompressor{}}
	files := corpus(t, 2<<20)
	a, b := newConversation("a", files), newConversation("b", files[7:])
	prev := map[*conversation][]byte{}
	for i := range 30 {
		for _, conv := range []*conversation{a, b} {
			body := conv.step()
			post(t, c, body)
			r := log.last(1)[0]
			if i > 0 {
				h := sha256.Sum256(prev[conv])
				if r.encoding != "dcb" || r.dict != sfBytes(h[:]) {
					t.Fatalf("step %d of %s: %+v did not use its own previous body", i, conv.name, r)
				}
			}
			prev[conv] = body
		}
	}

	// Concurrently, each goroutine must still find its own history.
	var wg sync.WaitGroup
	for _, name := range []string{"c", "d", "e"} {
		wg.Go(func() {
			conv := newConversation(name, files[len(name):])
			for range 15 {
				post(t, c, conv.step())
			}
		})
	}
	wg.Wait()
	dcb := 0
	for _, r := range log.last(45) {
		if r.status != 200 {
			t.Fatalf("concurrent request failed: %+v", r)
		}
		if r.encoding == "dcb" {
			dcb++
		}
	}
	if dcb < 40 {
		t.Fatalf("only %d of 45 concurrent steps used a dictionary", dcb)
	}
}

func TestServerRestart(t *testing.T) {
	var log wireLog
	srv := echoServer(t, &log, nil)
	dc := &DictCompressor{}
	c := &transport.Client{BaseURL: srv.URL, Compress: dc}
	conv := newConversation("a", corpus(t, 1<<20))
	for range 5 {
		post(t, c, conv.step())
	}
	log.restart()
	post(t, c, conv.step()) // dcb miss, then br
	post(t, c, conv.step()) // back to dcb
	got := log.last(3)
	if got[0].encoding != "dcb" || got[0].status != 400 || got[1].encoding != "br" || got[1].status != 200 ||
		got[2].encoding != "dcb" || got[2].status != 200 {
		t.Fatalf("restart sequence: %+v", got)
	}
}

// A server that decodes br but keeps no dictionaries never acknowledges,
// so the client never sends it dcb.
func TestServerWithoutStore(t *testing.T) {
	var encs []string
	h := DecodeRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.Copy(io.Discard, r.Body) }), nil, Options{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		encs = append(encs, r.Header.Get("Content-Encoding"))
		h.ServeHTTP(w, r)
	}))
	defer srv.Close()
	c := &transport.Client{BaseURL: srv.URL, Compress: &DictCompressor{}}
	conv := newConversation("a", corpus(t, 1<<20))
	for range 5 {
		resp, err := c.Post(t.Context(), "test", "/", conv.step(), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	if strings.Join(encs, ",") != "br,br,br,br,br" {
		t.Fatalf("encodings %v", encs)
	}
}

// sigAuth stands in for SigV4: it signs the encoding, the dictionary
// header and the exact bytes sent; the server checks before decoding.
func sigAuth() transport.Authorizer {
	return transport.AuthFunc(func(_ context.Context, req *http.Request, body []byte) error {
		req.Header.Set("X-Sig", sig(req.Header, body))
		return nil
	})
}

func sig(h http.Header, body []byte) string {
	m := sha256.New()
	io.WriteString(m, h.Get("Content-Encoding")+"\n"+h.Get(HeaderAvailable)+"\n"+h.Get(HeaderDigest)+"\n")
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}

func TestAuthSeesFinalBytes(t *testing.T) {
	var log wireLog
	bad := 0
	srv := echoServer(t, &log, func(r *http.Request, raw []byte) {
		if r.Header.Get("X-Sig") != sig(r.Header, raw) {
			bad++
		}
	})
	c := &transport.Client{BaseURL: srv.URL, Compress: &DictCompressor{}, Auth: sigAuth()}
	conv := newConversation("a", corpus(t, 1<<20))
	for i := range 6 {
		if i == 4 {
			log.restart() // the dcb → br resend must be signed afresh
		}
		post(t, c, conv.step())
	}
	if bad != 0 {
		t.Fatalf("%d requests carried a signature over other bytes", bad)
	}
}

// rawPost sends a hand-built request through the middleware.
func rawPost(t *testing.T, h http.Handler, enc string, body []byte, hdr http.Header) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body))
	req.Header.Set("Content-Encoding", enc)
	for k, v := range hdr {
		req.Header[k] = v
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func dcbBody(t *testing.T, dict, body []byte, hash [32]byte) []byte {
	t.Helper()
	d, _ := brrr.PrepareDictionary(dict)
	var buf bytes.Buffer
	buf.WriteString(dcbMagic)
	buf.Write(hash[:])
	w, err := brrr.NewWriterOptions(&buf, dictLevel, brrr.WriterOptions{Dictionaries: []*brrr.PreparedDictionary{d}})
	if err != nil {
		t.Fatal(err)
	}
	w.Write(body)
	w.Close()
	return buf.Bytes()
}

func TestDecodeRejects(t *testing.T) {
	store := NewMemoryStore(1<<30, 0)
	dict := bytes.Repeat([]byte(`{"role":"tool","content":"package main"},`), 4096)
	hash := sha256.Sum256(dict)
	store.Put(DictKey{Scope: "acct", Hash: hash}, dict)
	other := sha256.Sum256([]byte("other"))
	good := append(bytes.Clone(dict), `{"role":"user"}`...)
	// A client holding other bytes under the same hash decodes to garbage,
	// which only Repr-Digest catches.
	wrong := bytes.Repeat([]byte(`{"role":"user","content":"different"},`), 4096)
	wrongBody := append(bytes.Clone(wrong), "!"...)
	goodDcb := dcbBody(t, dict, good, hash)
	gz := func(b []byte) []byte {
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		zw.Write(b)
		zw.Close()
		return buf.Bytes()
	}
	br := func(b []byte) []byte { out, _ := brrr.Compress(b, 4); return out }
	zeros := make([]byte, 80<<20)
	digest := func(b []byte) http.Header {
		h := sha256.Sum256(b)
		return http.Header{HeaderDigest: {"sha-256=" + sfBytes(h[:])}}
	}

	var seen []byte
	h := DecodeRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen, _ = io.ReadAll(r.Body)
	}), store, Options{MaxBody: 64 << 20, Scope: testScope})
	for _, tc := range []struct {
		name   string
		enc    string
		body   []byte
		hdr    http.Header
		status int
		miss   bool
	}{
		{"dcb ok", "dcb", goodDcb, digest(good), 200, false},
		{"dcb bad magic", "dcb", append([]byte("\xffDCX"), goodDcb[4:]...), nil, 400, false},
		{"dcb truncated header", "dcb", goodDcb[:20], nil, 400, false},
		{"dcb truncated stream", "dcb", goodDcb[:len(goodDcb)-3], nil, 400, false},
		{"dcb garbage stream", "dcb", append(bytes.Clone(goodDcb[:dcbHeaderLen]), bytes.Repeat([]byte{0xa5}, 200)...), nil, 400, false},
		{"dcb unknown dictionary", "dcb", append(append([]byte(dcbMagic), other[:]...), goodDcb[dcbHeaderLen:]...), nil, 400, true},
		{"dcb header hash mismatch", "dcb", goodDcb, http.Header{HeaderAvailable: {sfBytes(other[:])}}, 400, false},
		{"dcb wrong dictionary", "dcb", dcbBody(t, wrong, wrongBody, hash), digest(wrongBody), 400, false},
		{"gzip bomb", "gzip", gz(zeros), nil, 413, false},
		{"br bomb", "br", br(zeros), nil, 413, false},
		{"dcb bomb", "dcb", dcbBody(t, dict, bytes.Repeat(dict, 12), hash), nil, 413, false},
		{"dcb within DictRatio", "dcb", dcbBody(t, dict, bytes.Repeat(dict, 4), hash), nil, 200, false},
		{"gzip garbage", "gzip", []byte("not gzip at all"), nil, 400, false},
		{"zstd passes through", "zstd", []byte("opaque"), nil, 200, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seen = nil
			rec := rawPost(t, h, tc.enc, tc.body, tc.hdr)
			if rec.Code != tc.status || (rec.Header().Get(HeaderUnavailable) == "?1") != tc.miss {
				t.Fatalf("status %d miss %q: %s", rec.Code, rec.Header().Get(HeaderUnavailable), rec.Body)
			}
			if tc.name == "dcb ok" && !bytes.Equal(seen, good) {
				t.Fatal("handler saw a different body")
			}
		})
	}
}

func TestStoreOnlyOnSuccess(t *testing.T) {
	store := NewMemoryStore(1<<30, time.Minute)
	status := 500
	h := DecodeRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status != 0 {
			w.WriteHeader(status)
		}
	}), store, Options{Scope: testScope})
	body := bytes.Repeat([]byte("x"), 40<<10)
	hdr := http.Header{HeaderStore: {"?1"}}
	if rec := rawPost(t, h, "", body, hdr); rec.Header().Get(HeaderStored) != "" {
		t.Fatal("acknowledged a failed request")
	}
	if n, _ := store.Held(); n != 0 {
		t.Fatal("stored a failed request")
	}
	status = 0 // handler writes nothing: implicit 200
	rec := rawPost(t, h, "", body, hdr)
	sum := sha256.Sum256(body)
	if got := rec.Header().Get(HeaderStored); got != sfBytes(sum[:])+";ttl=60" {
		t.Fatalf("ack %q", got)
	}
	if _, ok := store.Get(DictKey{Scope: "acct", Hash: sum}); !ok {
		t.Fatal("not stored")
	}
}

func TestMemoryStore(t *testing.T) {
	now := time.Unix(0, 0)
	s := NewMemoryStore(100+2*entryOverhead, time.Minute)
	s.now = func() time.Time { return now }
	k := func(i byte, scope string) DictKey { return DictKey{Scope: scope, Hash: [32]byte{i}} }
	s.Put(k(1, ""), make([]byte, 40))
	s.Put(k(2, ""), make([]byte, 40))
	if _, ok := s.Get(k(1, "tenant")); ok {
		t.Fatal("scopes must not share dictionaries")
	}
	s.Get(k(1, "")) // 2 is now least recently used
	s.Put(k(3, ""), make([]byte, 40))
	if _, ok := s.Get(k(2, "")); ok {
		t.Fatal("LRU entry not evicted by bytes")
	}
	s.Put(k(4, ""), make([]byte, 200+2*entryOverhead))
	if _, ok := s.Get(k(4, "")); ok {
		t.Fatal("oversized entry stored")
	}
	now = now.Add(50 * time.Second)
	s.Get(k(1, "")) // slides 1's TTL
	now = now.Add(20 * time.Second)
	if _, ok := s.Get(k(3, "")); ok {
		t.Fatal("expired entry served")
	}
	if _, ok := s.Get(k(1, "")); !ok {
		t.Fatal("TTL should slide on use")
	}
	if n, b := s.Held(); n != 1 || b != 40+entryOverhead {
		t.Fatalf("held %d entries %d bytes", n, b)
	}
	// Idle: nothing calls Get or Put, so only Sweep bounds retention.
	now = now.Add(2 * time.Minute)
	if n, _ := s.Held(); n != 1 {
		t.Fatal("expired without a sweep")
	}
	s.Sweep(now)
	if n, b := s.Held(); n != 0 || b != 0 {
		t.Fatalf("Sweep left %d entries %d bytes", n, b)
	}
}

func TestDictCompressorLimits(t *testing.T) {
	dc := &DictCompressor{MaxEntries: 2, MaxBytes: 10 << 20}
	ack := func(body []byte) {
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		if _, enc, ok := dc.Compress(req, body); !ok || enc == "" {
			t.Fatal("not compressed")
		}
		sum := sha256.Sum256(body)
		dc.Observe(req, body, &http.Response{StatusCode: 200, Header: http.Header{HeaderStored: {sfBytes(sum[:])}}})
	}
	for i := range 3 {
		ack(bytes.Repeat([]byte{'a' + byte(i)}, 64<<10))
	}
	if n, _ := dc.Held(); n != 2 {
		t.Fatalf("MaxEntries: %d", n)
	}
	ack(bytes.Repeat([]byte("big"), 2<<20)) // 6 MiB costs ~20 MiB
	if n, b := dc.Held(); b > 10<<20 || n != 2 {
		t.Fatalf("MaxBytes: %d entries %d bytes", n, b)
	}
	// A forged acknowledgment for other bytes is ignored.
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	body := bytes.Repeat([]byte("z"), 64<<10)
	dc.Compress(req, body)
	dc.Observe(req, body, &http.Response{StatusCode: 200, Header: http.Header{HeaderStored: {sfBytes(make([]byte, 32))}}})
	if n, _ := dc.Held(); n != 2 {
		t.Fatal("remembered a body the server did not store")
	}
}

func TestDictCompressorExpiry(t *testing.T) {
	now := time.Unix(0, 0)
	dc := &DictCompressor{now: func() time.Time { return now }}
	body := bytes.Repeat([]byte("hello dictionary "), 8<<10)
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	dc.Compress(req, body)
	sum := sha256.Sum256(body)
	dc.Observe(req, body, &http.Response{StatusCode: 200, Header: http.Header{HeaderStored: {sfBytes(sum[:]) + ";ttl=60"}}})
	next := append(bytes.Clone(body), "more"...)
	if _, enc, _ := dc.Compress(httptest.NewRequest(http.MethodPost, "/", nil), next); enc != "dcb" {
		t.Fatalf("got %s", enc)
	}
	now = now.Add(55 * time.Second) // past ttl minus 10%
	if _, enc, _ := dc.Compress(httptest.NewRequest(http.MethodPost, "/", nil), next); enc != "br" {
		t.Fatalf("used a dictionary the server has likely dropped: %s", enc)
	}
}

func TestCommonPrefix(t *testing.T) {
	a := bytes.Repeat([]byte("0123456789"), 1000)
	for _, tc := range []struct {
		chunks [][]byte
		b      []byte
		want   int
	}{
		{nil, a, 0},
		{[][]byte{a}, a, len(a)},
		{[][]byte{a[:100], a[100:]}, a, len(a)},
		{[][]byte{a[:100], a[100:]}, a[:150], 150},
		{[][]byte{a[:100], a[100:]}, append(bytes.Clone(a[:777]), 'x'), 777},
		{[][]byte{a[:3]}, a, 3},
	} {
		if got := commonPrefix(tc.chunks, tc.b); got != tc.want {
			t.Errorf("got %d want %d", got, tc.want)
		}
	}
}

func FuzzCommonPrefix(f *testing.F) {
	f.Add([]byte("hello world"), []byte("hello there"), 3)
	f.Fuzz(func(t *testing.T, a, b []byte, split int) {
		var chunks [][]byte
		if split > 0 && split < len(a) {
			chunks = [][]byte{a[:split], a[split:]}
		} else {
			chunks = [][]byte{a}
		}
		want := 0
		for want < len(a) && want < len(b) && a[want] == b[want] {
			want++
		}
		if got := commonPrefix(chunks, b); got != want {
			t.Fatalf("got %d want %d", got, want)
		}
	})
}

// FuzzDecodeRequests feeds arbitrary bodies under every encoding: no
// panics, and nothing over the limits reaches the handler.
func FuzzDecodeRequests(f *testing.F) {
	dict := []byte(strings.Repeat(`{"role":"tool","content":"x"}`, 100))
	hash := sha256.Sum256(dict)
	store := NewMemoryStore(1<<20, 0)
	store.Put(DictKey{Scope: "acct", Hash: hash}, dict)
	opts := Options{MaxBody: 1 << 20, Scope: testScope}
	h := DecodeRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if int64(len(b)) > opts.MaxBody {
			panic("limit exceeded")
		}
	}), store, opts)
	br, _ := brrr.Compress(dict, 4)
	f.Add(uint8(0), br)
	f.Add(uint8(2), append(append([]byte(dcbMagic), hash[:]...), br...))
	f.Fuzz(func(t *testing.T, e uint8, body []byte) {
		enc := []string{"br", "gzip", "dcb", ""}[e%4]
		req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body))
		req.Header.Set("Content-Encoding", enc)
		req.Header.Set(HeaderStore, "?1")
		h.ServeHTTP(httptest.NewRecorder(), req)
	})
}
