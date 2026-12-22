package brotli

import (
	"bytes"
	"crypto/sha256"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	brrr "github.com/molecule-man/go-brrr"
)

// decodeWithDict decodes a raw brotli stream the way DecodeRequests does.
func decodeWithDict(dict, stream []byte) ([]byte, error) {
	r, err := brrr.NewReaderOptions(bytes.NewReader(stream), brrr.ReaderOptions{Dictionaries: [][]byte{dict}})
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}

// splitChunks cuts dict the way DictCompressor does, so the encoder sees
// several chunks while the decoder gets one dictionary.
func splitChunks(dict []byte, size int) [][]byte {
	var out [][]byte
	for len(dict) > size && len(out) < maxChunks-1 {
		out = append(out, dict[:size:size])
		dict = dict[size:]
	}
	return append(out, dict)
}

// checkPrefixed encodes body (whose first k bytes are dict's) and decodes
// it with go-brrr and, when available, the reference brotli CLI.
func checkPrefixed(t testing.TB, dict, body []byte, k int) []byte {
	t.Helper()
	if !bytes.Equal(body[:k], dict[:k]) {
		t.Fatalf("bad test: body[:%d] differs from the dictionary", k)
	}
	stream := mustPrefixed(t, nil, splitChunks(dict, chunkSize), body, k)
	got, err := decodeWithDict(dict, stream)
	if err != nil {
		t.Fatalf("k=%d body=%d dict=%d: decode: %v", k, len(body), len(dict), err)
	}
	if !bytes.Equal(got, body) {
		t.Fatalf("k=%d body=%d dict=%d: decoded %d bytes that differ from the body", k, len(body), len(dict), len(got))
	}
	return stream
}

func mustPrefixed(t testing.TB, dst []byte, chunks [][]byte, body []byte, k int) []byte {
	t.Helper()
	out, ok := encodePrefixed(dst, chunks, body, k)
	if !ok {
		t.Fatalf("encodePrefixed refused k=%d body=%d", k, len(body))
	}
	return out
}

// referenceBrotli returns the C brotli CLI (1.1+ for -D), from
// $BROTLI_CLI or PATH.
func referenceBrotli(t testing.TB) string {
	if p := os.Getenv("BROTLI_CLI"); p != "" {
		return p
	}
	p, err := exec.LookPath("brotli")
	if err != nil {
		t.Skip("no reference brotli CLI; set BROTLI_CLI")
	}
	return p
}

func decodeWithCLI(t testing.TB, cli string, dict, stream []byte) []byte {
	t.Helper()
	dir := t.TempDir()
	dp, sp := filepath.Join(dir, "dict"), filepath.Join(dir, "body.br")
	if err := os.WriteFile(dp, dict, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sp, stream, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(cli, "-d", "-c", "-D", dp, sp).Output()
	if err != nil {
		t.Fatalf("reference brotli: %v", err)
	}
	return out
}

type prefixCase struct {
	name string
	dict []byte
	body []byte
	k    int
}

func prefixCases(t testing.TB) []prefixCase {
	src := bytes.Join(corpus(t, 4<<20), nil)
	rng := rand.New(rand.NewPCG(1, 2))
	random := func(n int) []byte {
		b := make([]byte, n)
		for i := range b {
			b[i] = byte(rng.Uint32())
		}
		return b
	}
	cat := func(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
	small := src[:300]
	mid := src[:200<<10]
	big := src[:3<<20+12345] // several chunks
	newText := src[3<<20+20000 : 3<<20+60000]
	var cases []prefixCase
	for _, d := range []struct {
		name string
		b    []byte
	}{{"small", small}, {"mid", mid}, {"big", big}} {
		dict := d.b
		n := len(dict)
		add := func(name string, body []byte, k int) {
			cases = append(cases, prefixCase{d.name + "/" + name, dict, body, k})
		}
		add("k=0 unrelated body", newText, 0)
		add("k=0 body is the dictionary", dict, 0)
		add("k=len empty delta", dict, n)
		add("k=len new text", cat(dict, newText), n)
		add("k=len one byte", cat(dict, []byte("x")), n)
		add("k=len two bytes", cat(dict, []byte("xy")), n)
		add("k=1", cat(dict[:1], newText), 1)
		add("k=2", cat(dict[:2], newText), 2)
		add("k=3", cat(dict[:3], newText), 3)
		add("closing rewritten, re-read", cat(dict[:n-2], []byte(`,{"r":`), dict[n/3:n/3+n/4], []byte("]}")), n-2)
		add("re-read twice", cat(dict[:n-1], dict[:n/2], dict[n/4:n/2], dict[:n/2]), n-1)
		add("delta repeats itself", cat(dict, bytes.Repeat(newText[:1000], 30)), n)
		add("random delta", cat(dict, random(5000)), n)
		add("diverges midway", cat(dict[:n/2], []byte("EDIT"), dict[n/2+10:]), n/2)
		add("body shorter than dictionary", dict[:n/2], n/2)
		add("k below the common prefix", cat(dict, newText), n/3)
		add("random dictionary bytes copied", cat(dict[:n-5], random(100), dict[n-5:]), n-5)
	}
	rnd := random(100 << 10)
	cases = append(cases,
		prefixCase{"random dict re-read", rnd, cat(rnd, rnd[5000:90000]), len(rnd)},
		prefixCase{"empty body", small, nil, 0},
		prefixCase{"zeros", make([]byte, 70000), make([]byte, 300000), 70000},
	)
	return cases
}

func TestPrefixRoundTrip(t *testing.T) {
	for _, tc := range prefixCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			stream := checkPrefixed(t, tc.dict, tc.body, tc.k)
			t.Logf("%d bytes (k=%d) -> %d", len(tc.body), tc.k, len(stream))
		})
	}
}

func TestPrefixReferenceDecoder(t *testing.T) {
	cli := referenceBrotli(t)
	for _, tc := range prefixCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			stream := checkPrefixed(t, tc.dict, tc.body, tc.k)
			if got := decodeWithCLI(t, cli, tc.dict, stream); !bytes.Equal(got, tc.body) {
				t.Fatalf("reference brotli decoded %d bytes that differ from the %d-byte body", len(got), len(tc.body))
			}
		})
	}
}

// TestPrefixLong copies prefixes longer than one meta-block (16 MiB),
// around the boundaries, from a dictionary larger than the window.
func TestPrefixLong(t *testing.T) {
	if testing.Short() {
		t.Skip("allocates ~200 MiB")
	}
	src := bytes.Join(corpus(t, 4<<20), nil)
	dict := make([]byte, 0, 40<<20)
	for i := 0; len(dict) < 40<<20; i++ {
		dict = append(dict, src[i*997%len(src):]...)
	}
	dict = dict[:40<<20]
	tail := src[:50000]
	var cli string
	if p := os.Getenv("BROTLI_CLI"); p != "" {
		cli = p
	} else if p, err := exec.LookPath("brotli"); err == nil {
		cli = p
	}
	for _, k := range []int{maxMetaBlock - 1, maxMetaBlock, maxMetaBlock + 1, maxMetaBlock + 2, 2*maxMetaBlock + 1, 33 << 20, len(dict)} {
		body := append(bytes.Clone(dict[:k]), tail...)
		stream := checkPrefixed(t, dict, body, k)
		if cli != "" {
			if got := decodeWithCLI(t, cli, dict, stream); !bytes.Equal(got, body) {
				t.Fatalf("k=%d: reference brotli decoded a different body", k)
			}
		}
		t.Logf("k=%d: %d bytes -> %d", k, len(body), len(stream))
	}
	// Refused, for go-brrr to handle: a tail longer than a meta-block, and
	// a dictionary whose start is beyond the longest codable distance.
	if _, ok := encodePrefixed(nil, splitChunks(dict, chunkSize), append(bytes.Clone(dict[:1<<20]), dict[:maxMetaBlock]...), 1<<20); ok {
		t.Fatal("accepted a tail of a whole meta-block")
	}
	huge := append(bytes.Clone(dict), dict[:maxDist-maxBackward-len(dict)+1]...)
	if _, ok := encodePrefixed(nil, splitChunks(huge, chunkSize), huge, len(huge)); ok {
		t.Fatal("accepted a dictionary too long to reach its start")
	}
}

// FuzzPrefixRoundTrip builds bodies that share a prefix with a random
// dictionary, then append literals, dictionary copies and self copies.
func FuzzPrefixRoundTrip(f *testing.F) {
	f.Add([]byte("hello hello world, dictionary text"), uint16(10), []byte{1, 0, 5, 9, 2, 3, 2, 8, 0, 'a', 'b', 'c'}, uint8(7))
	f.Add(bytes.Repeat([]byte(`{"role":"tool"}`), 200), uint16(3000), []byte{1, 10, 200, 40, 1, 0, 1, 255}, uint8(0))
	f.Add([]byte{}, uint16(0), []byte{0, 1, 2, 3}, uint8(1))
	f.Fuzz(func(t *testing.T, dict []byte, k uint16, ops []byte, chunk uint8) {
		kk := int(k) % (len(dict) + 1)
		body := bytes.Clone(dict[:kk])
		for len(ops) >= 4 {
			op, a, b, c := ops[0], int(ops[1]), int(ops[2]), int(ops[3])
			ops = ops[4:]
			switch op % 3 {
			case 0:
				body = append(body, ops[:min(len(ops), a%16)]...)
			case 1:
				if len(dict) > 0 {
					at := (a<<8 | b) % len(dict)
					body = append(body, dict[at:min(len(dict), at+c*4)]...)
				}
			case 2:
				if len(body) > 0 {
					at := (a<<8 | b) % len(body)
					body = append(body, body[at:min(len(body), at+c*4)]...)
				}
			}
		}
		if len(dict) == 0 {
			// Decoders reject empty dictionaries; the client never sends one.
			dict = []byte{0}
			kk = 0
		}
		stream := mustPrefixed(t, nil, splitChunks(dict, max(1, int(chunk))), body, kk)
		got, err := decodeWithDict(dict, stream)
		if err != nil {
			t.Fatalf("decode: %v", err)
		}
		if !bytes.Equal(got, body) {
			t.Fatalf("decoded body differs")
		}
	})
}

// TestPrefixBomb: a stream from the prefix path that expands past the
// dictionary allowance is still refused by the server.
func TestPrefixBomb(t *testing.T) {
	store := NewMemoryStore(1<<30, 0)
	dict := bytes.Repeat([]byte(`{"role":"tool","content":"package main"},`), 4096)
	hash := sha256.Sum256(dict)
	store.Put(DictKey{Scope: "acct", Hash: hash}, dict)
	h := DecodeRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}), store, Options{Scope: testScope})
	for _, tc := range []struct {
		copies int
		status int
	}{{12, 413}, {4, 200}} {
		body := bytes.Repeat(dict, tc.copies)
		wire := mustPrefixed(t, append([]byte(dcbMagic), hash[:]...), [][]byte{dict}, body, len(dict))
		if rec := rawPost(t, h, "dcb", wire, nil); rec.Code != tc.status {
			t.Fatalf("%d copies of the dictionary in %d wire bytes: status %d, want %d", tc.copies, len(wire), rec.Code, tc.status)
		}
	}
}

// TestPrefixWire compares, step by step through a conversation, the
// prefix path's wire bytes with go-brrr compressing the whole body
// against the same dictionary (the path it replaces).
// Run: WIRE_TABLE=1 go test -run TestPrefixWire -v
func TestPrefixWire(t *testing.T) {
	if os.Getenv("WIRE_TABLE") == "" {
		t.Skip("set WIRE_TABLE=1")
	}
	files := corpus(t, 5<<20)
	big := files[0]
	for _, f := range files {
		if len(f) > len(big) {
			big = f
		}
	}
	for _, conv := range []struct {
		name string
		c    *conversation
	}{
		{"new files", newConversation("a", files)},
		{"re-reads", newConversation("a", [][]byte{big})},
	} {
		var prev []byte
		var oldTotal, newTotal, steps int
		var oldTime, newTime time.Duration
		for len(prev) < 4<<20 {
			body := conv.c.step()
			if len(prev) >= defaultMinShared {
				e := &entry{size: len(prev), chunks: splitChunks(prev, chunkSize)}
				e.dicts = make([]*lazyDict, len(e.chunks))
				for i := range e.dicts {
					e.dicts[i] = new(lazyDict)
				}
				e.prepare()
				k := commonPrefix(e.chunks, body)
				start := time.Now()
				old, err := e.encodeBrrr(body)
				oldTime += time.Since(start)
				if err != nil {
					t.Fatal(err)
				}
				start = time.Now()
				stream := mustPrefixed(t, nil, e.chunks, body, k)
				newTime += time.Since(start)
				if got, err := decodeWithDict(prev, stream); err != nil || !bytes.Equal(got, body) {
					t.Fatalf("step %d: round trip failed: %v", steps, err)
				}
				oldTotal += len(old) - dcbHeaderLen
				newTotal += len(stream)
				steps++
				if steps%10 == 0 {
					t.Logf("%s step %d: body %d KiB, tail %d B: go-brrr %d B, prefix %d B", conv.name, steps, len(body)>>10, len(body)-k, len(old)-dcbHeaderLen, len(stream))
				}
			}
			prev = body
		}
		t.Logf("%s: %d steps, go-brrr %d B in %v, prefix %d B in %v (%+.1f%% wire)", conv.name, steps, oldTotal, oldTime, newTotal, newTime,
			100*(float64(newTotal)/float64(oldTotal)-1))
	}
}

// TestDictCompressorPrefixPath: an agent step goes through the prefix
// path, a body mostly new to the dictionary through go-brrr, and both
// decode on the server.
func TestDictCompressorPrefixPath(t *testing.T) {
	src := bytes.Join(corpus(t, 2<<20), nil)
	prev := src[:1<<20]
	dc := &DictCompressor{}
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	dc.Compress(req, prev)
	sum := sha256.Sum256(prev)
	dc.Observe(req, prev, &http.Response{StatusCode: 200, Header: http.Header{HeaderStored: {sfBytes(sum[:])}}})
	for _, tc := range []struct {
		name   string
		body   []byte
		prefix bool
	}{
		{"agent step", append(bytes.Clone(prev[:len(prev)-2]), src[1<<20:1<<20+20000]...), true},
		{"long tail", src[:1<<20+300<<10], false},
	} {
		out, enc, ok := dc.Compress(httptest.NewRequest(http.MethodPost, "/", nil), tc.body)
		if !ok || enc != "dcb" {
			t.Fatalf("%s: encoding %q", tc.name, enc)
		}
		k := commonPrefix([][]byte{prev}, tc.body)
		want := mustPrefixed(t, append([]byte(dcbMagic), sum[:]...), [][]byte{prev}, tc.body, k)
		if got := bytes.Equal(out, want); got != tc.prefix {
			t.Fatalf("%s: prefix path %v, want %v", tc.name, got, tc.prefix)
		}
		if got, err := decodeWithDict(prev, out[dcbHeaderLen:]); err != nil || !bytes.Equal(got, tc.body) {
			t.Fatalf("%s: decode: %v", tc.name, err)
		}
	}
}
