package object

import (
	"bytes"
	"encoding/json/jsontext"
	"fmt"
	"testing"
)

// bigDoc is an object of about size bytes: a list of records with
// strings, numbers, literals and nested members, no escapes.
func bigDoc(size int) []byte {
	var b bytes.Buffer
	b.WriteString(`{"title":"report","items":[`)
	for i := 0; b.Len() < size; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"id":%d,"name":"item number %d","score":%d.5,"ok":%v,"tags":["alpha","beta","gamma"],"meta":{"a":null,"b":"some text for the record"}}`, i, i, i%97, i%2 == 0)
	}
	b.WriteString(`],"done":true}`)
	return b.Bytes()
}

// bigString is one object holding one string of about size bytes.
func bigString(size int) []byte {
	return append(append([]byte(`{"text":"`), bytes.Repeat([]byte("lorem ipsum dolor sit amet "), size/27)...), `"}`...)
}

func deltas(doc []byte, n int) []string {
	out := make([]string, 0, n)
	step := (len(doc) + n - 1) / n
	for i := 0; i < len(doc); i += step {
		out = append(out, string(doc[i:min(i+step, len(doc))]))
	}
	return out
}

func foldAll(c *closer, ds []string) (changes int) {
	for _, d := range ds {
		if err := c.feed(d); err != nil {
			panic(err)
		}
		if _, ch := c.closed(); ch {
			changes++
		}
	}
	return changes
}

func BenchmarkCloserFold(b *testing.B) {
	for _, tc := range []struct {
		name string
		doc  []byte
	}{{"records1MB", bigDoc(1 << 20)}, {"onestring1MB", bigString(1 << 20)}} {
		ds := deltas(tc.doc, 5000)
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			c, _ := newCloser(nil)
			for b.Loop() {
				c.reset()
				foldAll(c, ds)
			}
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*len(ds)), "ns/delta")
		})
	}
}

// foldWork feeds the deltas and returns the bytes the scanner had to
// examine: each feed scans its delta plus whatever the previous feed left
// unverified in the current token (the closer's scanned field is how far
// the token is verified, so only the tail beyond it is looked at again),
// and the most any one feed left over. This is the cost the closer's doc
// promises to keep O(delta), counted instead of timed.
func foldWork(c *closer, ds []string) (scanned, maxCarry int) {
	carry := 0
	for _, d := range ds {
		scanned += len(d) + carry
		if err := c.feed(d); err != nil {
			panic(err)
		}
		c.closed()
		carry = len(c.buf) - c.off - c.scanned
		maxCarry = max(maxCarry, carry)
	}
	return scanned, maxCarry
}

// TestCloserFoldCost checks the properties the benchmark measures, with
// numbers that fail loudly: no allocation per byte or per delta once the
// buffers have grown, and work linear in the document, not quadratic.
// Work is counted in bytes scanned, not timed, so the result does not
// depend on the machine or its load.
func TestCloserFoldCost(t *testing.T) {
	// A token is verified as it arrives; what a feed leaves unverified is
	// at most a partial literal, number or escape.
	const maxCarry = 16
	for _, tc := range []struct {
		name string
		doc  []byte
	}{{"records", bigDoc(1 << 20)}, {"onestring", bigString(1 << 20)}} {
		ds := deltas(tc.doc, 5000)
		c, _ := newCloser(nil)
		foldAll(c, ds) // grow the buffers
		allocs := testing.AllocsPerRun(3, func() {
			c.reset()
			foldAll(c, ds)
		})
		if allocs > 5 { // 5000 deltas: any per-delta allocation shows
			t.Errorf("%s: %.0f allocations folding %d deltas of %d bytes", tc.name, allocs, len(ds), len(tc.doc))
		}
		// The same document in 4x as many deltas must not cost more to
		// scan: each byte is examined once, plus a bounded tail per feed.
		for _, n := range []int{5000, 20000} {
			ds := deltas(tc.doc, n)
			c.reset()
			work, carry := foldWork(c, ds)
			if carry > maxCarry {
				t.Errorf("%s, %d deltas: a feed left %d bytes of one token unverified (limit %d): they are scanned again", tc.name, n, carry, maxCarry)
			}
			if limit := len(tc.doc) + len(ds)*maxCarry; work > limit {
				t.Errorf("%s, %d deltas: scanned %d bytes for a %d-byte document (limit %d): cost depends on the delta count", tc.name, n, work, len(tc.doc), limit)
			}
		}
	}
}

func TestBigDocClosesToItself(t *testing.T) {
	doc := bigDoc(1 << 18)
	c, _ := newCloser(nil)
	foldAll(c, deltas(doc, 300))
	got, _ := c.closed()
	if !bytes.Equal(got, doc) {
		t.Fatalf("closed %d bytes differ from the %d-byte document", len(got), len(doc))
	}
	if !jsontext.Value(got).IsValid() {
		t.Fatal("invalid")
	}
}
