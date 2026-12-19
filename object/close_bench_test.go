package object

import (
	"bytes"
	"encoding/json/jsontext"
	"fmt"
	"testing"
	"time"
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

// TestCloserFoldCost checks the properties the benchmark measures, with
// numbers that fail loudly: no allocation per byte or per delta once the
// buffers have grown, and time linear in the document, not quadratic.
func TestCloserFoldCost(t *testing.T) {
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
		time1 := timeFold(tc.doc, 5000)
		// The same document in 4x as many deltas must not cost 4x as much
		// per byte: scanning is O(delta), so total time is about equal.
		time4 := timeFold(tc.doc, 20000)
		if time4 > 8*time1+50*time.Millisecond {
			t.Errorf("%s: 20000 deltas took %v, 5000 took %v: cost depends on the delta count", tc.name, time4, time1)
		}
	}
}

func timeFold(doc []byte, n int) time.Duration {
	ds := deltas(doc, n)
	c, _ := newCloser(nil)
	start := time.Now()
	foldAll(c, ds)
	return time.Since(start)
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
