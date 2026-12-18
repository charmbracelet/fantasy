package bench_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/credentials"

	"charm.land/fantasy/v2/adapters/bedrock/awsauth"
	"charm.land/fantasy/v2/benchmarks/bench"
	"charm.land/fantasy/v2/benchmarks/internal/hostinfo"
	"charm.land/fantasy/v2/benchmarks/libs"
	"charm.land/fantasy/v2/benchmarks/libs/all"
	bf "charm.land/fantasy/v2/internal/benchfixture"
)

// seed shuffles the order of libraries inside each benchmark, so no
// library always runs first (warm caches) or last (heap grown by the
// others). RUN.md passes a different seed per round.
var seed = flag.Uint64("seed", 0, "shuffle library order within each benchmark with this seed (0: report order)")

func TestMain(m *testing.M) {
	flag.Parse()
	if f := flag.Lookup("test.bench"); f != nil && f.Value.String() != "" {
		if l := hostinfo.Load(); l > 2 {
			fmt.Fprintf(os.Stderr, "WARNING: load average %.1f > 2; timings will not be publishable (see RUN.md)\n", l)
		}
	}
	os.Exit(m.Run())
}

func run(b *testing.B, work func(libs.Lib) func(*testing.B), keep func(libs.Lib) bool) {
	ls := all.Libs()
	if *seed != 0 {
		rand.New(rand.NewPCG(*seed, 0x9e3779b97f4a7c15)).Shuffle(len(ls), func(i, j int) { ls[i], ls[j] = ls[j], ls[i] })
	}
	for _, l := range ls {
		if keep == nil || keep(l) {
			b.Run(l.Key(), work(l))
		}
	}
}

func notFloor(l libs.Lib) bool { return l.Role != libs.RoleFloor }

// BenchmarkEncode: the 1.8 MB request, identical every iteration, to a
// capturing RoundTripper. The floor row sends encoding/json bytes
// prepared outside the loop: the transport alone.
func BenchmarkEncode(b *testing.B) { run(b, bench.Encode, nil) }

// BenchmarkEncodeGrowing: the 40 session prefixes in turn.
func BenchmarkEncodeGrowing(b *testing.B) { run(b, bench.EncodeGrowing, nil) }

// BenchmarkEncodeLoopback: the 1.8 MB request over loopback HTTP.
func BenchmarkEncodeLoopback(b *testing.B) { run(b, bench.EncodeLoopback, nil) }

// BenchmarkEncodeParallel: GOMAXPROCS concurrent 1.8 MB requests through
// one client; reports peak-heap-MB.
func BenchmarkEncodeParallel(b *testing.B) { run(b, bench.EncodeParallel, notFloor) }

// BenchmarkParse: the long recorded-shape stream, served in one write.
func BenchmarkParse(b *testing.B) { run(b, bench.Parse, nil) }

// BenchmarkParseTrickle: the same stream, one event per write and flush.
func BenchmarkParseTrickle(b *testing.B) { run(b, bench.ParseTrickle, nil) }

// BenchmarkTTFE: call to first delta, small request, warm connection.
func BenchmarkTTFE(b *testing.B) { run(b, bench.TTFE, nil) }

// BenchmarkTTFEBig: call to first delta with the 1.8 MB request.
func BenchmarkTTFEBig(b *testing.B) { run(b, bench.TTFEBig, nil) }

// BenchmarkSign is SigV4 over the 1.8 MB Converse body: fantasy v2's
// awsauth.Authorize against the signing aws-sdk-go-v2 does in its
// middleware (SHA-256 of the payload, then v4.Signer.SignHTTP).
func BenchmarkSign(b *testing.B) {
	body, err := bench.Request(mustFind(b, "api="+bf.Converse+"/role="+libs.RoleV2))
	if err != nil {
		b.Fatal(err)
	}
	creds := credentials.NewStaticCredentialsProvider("AKIDEXAMPLE", "secret", "")
	newReq := func() *http.Request {
		r, _ := http.NewRequest(http.MethodPost, "https://bedrock-runtime.us-east-1.amazonaws.com/model/m/converse-stream", bytes.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		return r
	}
	b.Run("api="+bf.Converse+"/role="+libs.RoleV2, func(b *testing.B) {
		a := awsauth.NewSigV4(creds, "us-east-1")
		b.SetBytes(int64(len(body)))
		b.ReportAllocs()
		for b.Loop() {
			if err := a.Authorize(b.Context(), newReq(), body); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("api="+bf.Converse+"/role="+libs.RoleSDK, func(b *testing.B) {
		s := v4.NewSigner()
		b.SetBytes(int64(len(body)))
		b.ReportAllocs()
		for b.Loop() {
			c, _ := creds.Retrieve(b.Context())
			sum := sha256.Sum256(body)
			if err := s.SignHTTP(b.Context(), c, newReq(), hex.EncodeToString(sum[:]), "bedrock", "us-east-1", time.Now()); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func mustFind(tb testing.TB, key string) libs.Lib {
	l, ok := all.Find(key)
	if !ok {
		tb.Fatalf("no library %s", key)
	}
	return l
}

// TestStreams checks that every library assembles what the fixture
// streamed, whole and trickled; a benchmark of a library that drops data
// would measure nothing.
func TestStreams(t *testing.T) {
	for _, l := range all.Libs() {
		if l.Role == libs.RoleFloor {
			continue
		}
		t.Run(l.Key(), func(t *testing.T) {
			for name, s := range map[string]bf.Spec{"long": bf.Long(l.API), "step": bf.Step(l.API, 3)} {
				if err := bench.CheckStream(l, s, false); err != nil {
					t.Errorf("%s: %v", name, err)
				}
			}
			if err := bench.CheckStream(l, bf.Step(l.API, 4), true); err != nil {
				t.Errorf("trickled: %v", err)
			}
		})
	}
}

// TestRequests checks that each library's 1.8 MB request matches fantasy
// v2's for the same API, apart from the commented per-library defaults in
// requests.go and a body-size tolerance; the report shows the same table.
func TestRequests(t *testing.T) {
	refs := map[string][]byte{}
	for _, l := range all.Libs() {
		if l.Role == libs.RoleFloor {
			continue
		}
		body, err := bench.Request(l)
		if err != nil {
			t.Errorf("%s: %v", l.Key(), err)
			continue
		}
		if l.Role == libs.RoleV2 {
			refs[l.API] = body
			t.Logf("%-40s %8d bytes (reference)", l.Key(), len(body))
			continue
		}
		c, err := bench.CheckRequest(l, refs[l.API], body)
		if err != nil {
			t.Errorf("%s: %v", l.Key(), err)
			continue
		}
		if err := c.Err(); err != nil {
			t.Errorf("%s: %v", l.Key(), err)
		}
		t.Logf("%-40s %8d bytes (%+.2f%%), allowed: %s", l.Key(), len(body), 100*c.SizeDelta, strings.Join(c.Rules, "; "))
	}
}
