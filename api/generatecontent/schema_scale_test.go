package generatecontent

import (
	"encoding/json/jsontext"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestSanitizeManyRequiredProperties: relaxIn looks the required names up
// in a set, not a scan per name, and keeps every name that is not the
// nullable reference into a cycle.
func TestSanitizeManyRequiredProperties(t *testing.T) {
	const n = 2000
	var sb strings.Builder
	sb.WriteString(`{"properties":{"up":{"anyOf":[{"$ref":"#"},{"type":"null"}]}`)
	for i := 0; i < n; i++ {
		sb.WriteString(`,"p` + strconv.Itoa(i) + `":{"type":"string"}`)
	}
	sb.WriteString(`},"required":["up"`)
	for i := 0; i < n; i++ {
		sb.WriteString(`,"p` + strconv.Itoa(i) + `"`)
	}
	sb.WriteString(`]}`)
	got := string(sanitize(jsontext.Value(sb.String())))
	if !strings.Contains(got, `"required":["p0","p1"`) || strings.Contains(got, `"required":["up"`) {
		t.Fatalf("required list not relaxed as expected: %s", got[:min(200, len(got))])
	}
	if !strings.Contains(got, `,"p`+strconv.Itoa(n-1)+`"]`) {
		t.Fatal("the last required property was dropped")
	}
}

// quadratic reports whether run, given 8 times the size n, takes near 64
// times as long rather than near 8. A busy machine can make any one timing
// look bad, so only a ratio that holds over many tries counts.
func quadratic(n int, run func(n int) func()) bool {
	timed := func(f func()) time.Duration {
		start := time.Now()
		f()
		return time.Since(start)
	}
	small, large := run(n), run(8*n)
	a, b := timed(small), timed(large)
	for range 20 {
		// Windows' system clock can read 0 for sub-millisecond runs; floor a
		// so a 0ns measurement never trips b >= 30*0.
		if b < 30*max(a, 500*time.Microsecond) {
			return false
		}
		a, b = min(a, timed(small)), min(b, timed(large))
	}
	return b >= 30*max(a, 500*time.Microsecond)
}

// TestRelaxScales: relaxing a schema whose every property is required costs
// its size, not the square of it.
func TestRelaxScales(t *testing.T) {
	if quadratic(1500, func(n int) func() {
		req, props := &node{kind: '['}, &node{kind: '{'}
		for i := range n {
			name := fmt.Sprintf("property_%06d", i)
			req.elems = append(req.elems, &node{kind: '"', raw: jsontext.Value(`"` + name + `"`)})
			props.keys = append(props.keys, name)
			props.elems = append(props.elems, &node{kind: 't', raw: jsontext.Value(`true`)})
		}
		root := &node{kind: '{', keys: []string{"required", "properties"}, elems: []*node{req, props}}
		return func() { root.relax() }
	}) {
		t.Error("the time grows with the square of the number of properties")
	}
}
