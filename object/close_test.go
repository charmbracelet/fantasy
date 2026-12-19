package object

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"

	"charm.land/fantasy/v2/internal/jsonshape"
	"charm.land/fantasy/v2/schema"
)

// oracle computes what a closer must return for prefix p by the slowest
// obvious route: a recursive-descent parse that builds a tree and keeps
// a member or element only when its value is complete, or is a container
// that has opened. It shares no code with the closer.
type oracle struct{ s []byte }

// tree is the oracle's answer: a decoded document, or none yet.
func partialTree(p []byte) (any, bool) {
	o := &oracle{p}
	v, ok, _, _ := o.value(0)
	return v, ok
}

func (o *oracle) ws(i int) int {
	for i < len(o.s) && strings.IndexByte(" \t\n\r", o.s[i]) >= 0 {
		i++
	}
	return i
}

// value parses the value at i. It returns the value, whether it belongs in
// the output, where it ends, and whether it ended before the input did.
func (o *oracle) value(i int) (v any, ok bool, end int, complete bool) {
	i = o.ws(i)
	n := len(o.s)
	if i >= n {
		return nil, false, n, false
	}
	switch c := o.s[i]; {
	case c == '{':
		m := map[string]any{}
		i = o.ws(i + 1)
		for first := true; ; first = false {
			if i >= n {
				return m, true, n, false
			}
			if o.s[i] == '}' {
				return m, true, i + 1, true
			}
			if !first {
				if o.s[i] != ',' {
					panic("oracle: expected comma in valid prefix")
				}
				i = o.ws(i + 1)
				if i >= n {
					return m, true, n, false
				}
			}
			k, kok, ke := o.str(i)
			if !kok {
				return m, true, n, false
			}
			i = o.ws(ke)
			if i >= n {
				return m, true, n, false
			}
			val, vok, ve, vc := o.value(i + 1) // skip the colon
			if vok {
				m[k.(string)] = val
			}
			if !vc {
				return m, true, n, false
			}
			i = o.ws(ve)
		}
	case c == '[':
		a := []any{}
		i = o.ws(i + 1)
		for first := true; ; first = false {
			if i >= n {
				return a, true, n, false
			}
			if o.s[i] == ']' {
				return a, true, i + 1, true
			}
			if !first {
				i = o.ws(i + 1) // the comma
				if i >= n {
					return a, true, n, false
				}
			}
			val, vok, ve, vc := o.value(i)
			if vok {
				a = append(a, val)
			}
			if !vc {
				return a, true, n, false
			}
			i = o.ws(ve)
		}
	case c == '"':
		s, sok, e := o.str(i)
		return s, sok, e, sok
	case c == '-' || '0' <= c && c <= '9':
		j := i
		for j < n && strings.IndexByte("0123456789+-.eE", o.s[j]) >= 0 {
			j++
		}
		if j == n {
			return nil, false, n, false
		}
		var f float64
		if err := json.Unmarshal(o.s[i:j], &f); err != nil {
			panic("oracle: " + err.Error())
		}
		return f, true, j, true
	default:
		for _, lit := range []struct {
			text string
			val  any
		}{{"true", true}, {"false", false}, {"null", nil}} {
			if c != lit.text[0] {
				continue
			}
			if i+len(lit.text) > n {
				return nil, false, n, false
			}
			return lit.val, true, i + len(lit.text), true
		}
		panic("oracle: bad value start")
	}
}

// str parses the string at i, or reports it unterminated.
func (o *oracle) str(i int) (any, bool, int) {
	for j := i + 1; j < len(o.s); j++ {
		switch o.s[j] {
		case '\\':
			j++
		case '"':
			var s string
			if err := json.Unmarshal(o.s[i:j+1], &s); err != nil {
				panic("oracle: " + err.Error())
			}
			return s, true, j + 1
		}
	}
	return nil, false, len(o.s)
}

// subset reports whether closed could be a partial view of full: every
// member and element it holds is in full, scalars equal.
func subset(closed, full any) bool {
	switch c := closed.(type) {
	case map[string]any:
		f, ok := full.(map[string]any)
		if !ok {
			return false
		}
		for k, v := range c {
			fv, ok := f[k]
			if !ok || !subset(v, fv) {
				return false
			}
		}
		return true
	case []any:
		f, ok := full.([]any)
		if !ok || len(c) > len(f) {
			return false
		}
		for i := range c {
			if !subset(c[i], f[i]) {
				return false
			}
		}
		return true
	}
	return reflect.DeepEqual(closed, full)
}

// gen writes a random JSON document with random whitespace.
type gen struct {
	r  *rand.Rand
	b  bytes.Buffer
	ws bool
}

func (g *gen) space() {
	if g.ws && g.r.IntN(3) == 0 {
		g.b.WriteString([]string{" ", "\n", "\t ", "\r\n  "}[g.r.IntN(4)])
	}
}

func (g *gen) str() {
	pool := []string{"", "a", "hello world", `q"uote`, `back\slash`, "line\nbreak", "é", "日本語", "😀 emoji", "\u0001ctl", "tab\t", "/slash", "</script>"}
	s := pool[g.r.IntN(len(pool))]
	if g.r.IntN(3) == 0 {
		s += pool[g.r.IntN(len(pool))]
	}
	b, _ := json.Marshal(s)
	if g.r.IntN(5) == 0 {
		b = bytes.ReplaceAll(b, []byte("é"), []byte(`\u00e9`)) // an escaped form of a seen rune
	}
	g.b.Write(b)
}

func (g *gen) number() {
	nums := []string{"0", "-0", "7", "-12", "1234567890", "3.14", "-0.5", "1e3", "2E-2", "1.5e+10", "123456789012345678901234567890", "0.000001"}
	g.b.WriteString(nums[g.r.IntN(len(nums))])
}

func (g *gen) value(depth int) {
	g.space()
	defer g.space()
	k := g.r.IntN(10)
	if depth > 4 && k >= 6 {
		k = g.r.IntN(6)
	}
	switch {
	case k < 2:
		g.str()
	case k < 4:
		g.number()
	case k < 5:
		g.b.WriteString([]string{"true", "false", "null"}[g.r.IntN(3)])
	case k < 8:
		g.object(depth)
	default:
		g.b.WriteByte('[')
		for i, n := 0, g.r.IntN(5); i < n; i++ {
			if i > 0 {
				g.b.WriteByte(',')
			}
			g.value(depth + 1)
		}
		g.b.WriteByte(']')
	}
}

func (g *gen) object(depth int) {
	g.b.WriteByte('{')
	for i, n := 0, g.r.IntN(5); i < n; i++ {
		if i > 0 {
			g.b.WriteByte(',')
		}
		g.space()
		fmt.Fprintf(&g.b, `"k%d"`, i) // distinct names: a duplicate is not valid for the decoders
		g.space()
		g.b.WriteByte(':')
		g.value(depth + 1)
	}
	g.b.WriteByte('}')
}

func randomDoc(seed1, seed2 uint64) []byte {
	g := &gen{r: rand.New(rand.NewPCG(seed1, seed2)), ws: seed1&1 == 1}
	g.object(0)
	return g.b.Bytes()
}

// checkPrefixes feeds doc to a closer in random chunks and checks every
// state against the oracle, the original document and the previous
// state.
func checkPrefixes(t testing.TB, sch jsontext.Value, doc []byte, chunkSeed uint64) {
	t.Helper()
	var full any
	if err := json.Unmarshal(doc, &full); err != nil {
		t.Fatalf("generated an invalid document %q: %v", doc, err)
	}
	c := newCloser(shapeOf(t, sch))
	r := rand.New(rand.NewPCG(chunkSeed, 7))
	var prev any
	var prevDoc []byte
	for pos := 0; pos < len(doc); {
		n := 1 + r.IntN(1+r.IntN(40))
		if r.IntN(4) == 0 {
			n = 1
		}
		start := pos
		pos = min(pos+n, len(doc))
		if err := c.feed(string(doc[start:pos])); err != nil {
			t.Fatalf("prefix %q: %v", doc[:pos], err)
		}
		got, changed := c.closed()
		got = bytes.Clone(got)
		if changed != !bytes.Equal(got, prevDoc) {
			t.Fatalf("prefix %q: changed = %v but closed %q after %q", doc[:pos], changed, got, prevDoc)
		}
		want, wantOK := partialTree(doc[:pos])
		if (got == nil) == wantOK {
			t.Fatalf("prefix %q: closed %q, oracle has a document: %v", doc[:pos], got, wantOK)
		}
		if got == nil {
			continue
		}
		if !jsontext.Value(got).IsValid() {
			t.Fatalf("prefix %q: closed %q is not valid JSON", doc[:pos], got)
		}
		var tree any
		if err := json.Unmarshal(got, &tree); err != nil {
			t.Fatalf("prefix %q: decode closed %q: %v", doc[:pos], got, err)
		}
		if !reflect.DeepEqual(tree, want) {
			t.Fatalf("prefix %q:\n closed %q\n    got %v\n   want %v", doc[:pos], got, tree, want)
		}
		if !subset(tree, full) {
			t.Fatalf("prefix %q: closed %q invents content absent from the document", doc[:pos], got)
		}
		if prev != nil && !subset(prev, tree) {
			t.Fatalf("prefix %q: closed %q does not extend the earlier %q", doc[:pos], got, prevDoc)
		}
		prev, prevDoc = tree, got
	}
	got, _ := c.closed()
	var tree any
	if err := json.Unmarshal(got, &tree); err != nil || !reflect.DeepEqual(tree, full) {
		t.Fatalf("complete document %q closed as %q (%v)", doc, got, err)
	}
}

func FuzzCloserPrefixes(f *testing.F) {
	for i := range uint64(40) {
		f.Add(i, i*7919, i*31)
	}
	f.Fuzz(func(t *testing.T, s1, s2, chunk uint64) {
		checkPrefixes(t, nil, randomDoc(s1, s2), chunk)
	})
}

// fzNode is a struct of optionals: any partial document of it decodes.
type fzNode struct {
	Name  *string        `json:"name,omitzero"`
	Count *int           `json:"count,omitzero"`
	Score *float64       `json:"score,omitzero"`
	OK    *bool          `json:"ok,omitzero"`
	Tags  []string       `json:"tags,omitzero"`
	Kids  []fzNode       `json:"kids,omitzero"`
	Child *fzNode        `json:"child,omitzero"`
	Meta  map[string]int `json:"meta,omitzero"`
}

func randomNode(r *rand.Rand, depth int) fzNode {
	var n fzNode
	if r.IntN(2) == 0 {
		s := []string{"", "a b", `q"`, "é😀", "x\ny"}[r.IntN(5)]
		n.Name = &s
	}
	if r.IntN(2) == 0 {
		v := r.IntN(2000000) - 1000
		n.Count = &v
	}
	if r.IntN(2) == 0 {
		v := r.NormFloat64() * 1e3
		n.Score = &v
	}
	if r.IntN(2) == 0 {
		v := r.IntN(2) == 0
		n.OK = &v
	}
	for range r.IntN(4) {
		n.Tags = append(n.Tags, []string{"x", "yy", "z\"z", "ü"}[r.IntN(4)])
	}
	if r.IntN(2) == 0 {
		n.Meta = map[string]int{"a": r.IntN(100), "b": r.IntN(100)}
	}
	if depth < 4 {
		for range r.IntN(3) {
			n.Kids = append(n.Kids, randomNode(r, depth+1))
		}
		if r.IntN(3) == 0 {
			c := randomNode(r, depth+1)
			n.Child = &c
		}
	}
	return n
}

// TestCloserDecodesIntoSchemaType: every prefix of a document of a
// struct of optionals closes into JSON that strictly decodes into the
// struct, and the closer accepts all of it under the struct's schema
// (recursive, so $ref).
func FuzzCloserTyped(f *testing.F) {
	sch := schema.For[fzNode]()
	for i := range uint64(30) {
		f.Add(i, i*131)
	}
	f.Fuzz(func(t *testing.T, seed, chunk uint64) {
		r := rand.New(rand.NewPCG(seed, 99))
		n := randomNode(r, 0)
		doc, err := json.Marshal(n)
		if err != nil {
			t.Fatal(err)
		}
		if seed&1 == 1 {
			v := jsontext.Value(doc)
			if err := v.Indent(); err != nil {
				t.Fatal(err)
			}
			doc = v
		}
		checkPrefixes(t, sch, doc, chunk)
		c := newCloser(shapeOf(t, sch))
		for i := 0; i < len(doc); i += 5 {
			if err := c.feed(string(doc[i:min(i+5, len(doc))])); err != nil {
				t.Fatal(err)
			}
			got, _ := c.closed()
			if got == nil {
				continue
			}
			var back fzNode
			if err := json.Unmarshal(got, &back, json.RejectUnknownMembers(true)); err != nil {
				t.Fatalf("prefix %q closed as %q does not decode: %v", doc[:min(i+5, len(doc))], got, err)
			}
		}
	})
}

// FuzzCloserBytes feeds arbitrary bytes. The closer must accept exactly
// the valid prefixes (decided by jsontext's tokenizer), and what it
// returns must be valid JSON.
func FuzzCloserBytes(f *testing.F) {
	for _, s := range []string{`{"a":1}`, `{"a":[1,2,{"b":"c`, `{"a":tru`, `{"a" 1}`, `[1,]`, `{"a":"\ud800"}`, `{"a":01}`, `{"a":1e}`, `{,}`, "{\"a\":\"\x01\"}", `{"a":"é`, `{"a":-}`} {
		f.Add([]byte(s), uint8(3))
	}
	f.Fuzz(func(t *testing.T, in []byte, step uint8) {
		c := newCloser(nil)
		var ferr error
		for i := 0; i < len(in) && ferr == nil; i += int(step)%9 + 1 {
			ferr = c.feed(string(in[i:min(i+int(step)%9+1, len(in))]))
		}
		got, _ := c.closed()
		if got != nil && !jsontext.Value(got).IsValid() {
			t.Fatalf("input %q closed as invalid %q", in, got)
		}
		if t := bytes.TrimLeft(in, " \t\r\n"); len(t) == 0 || t[0] != '{' && t[0] != '[' {
			return // the tokenizer reads a top-level scalar run such as 00 as two values: no oracle
		}
		d := jsontext.NewDecoder(bytes.NewReader(in), jsontext.AllowDuplicateNames(true))
		var derr error
		for derr == nil {
			_, derr = d.ReadToken()
		}
		prefixOK := errors.Is(derr, io.EOF) || errors.Is(derr, io.ErrUnexpectedEOF)
		switch {
		case ferr == nil && !prefixOK && c.state != sDone:
			t.Fatalf("input %q: closer accepts, tokenizer says %v", in, derr)
		case ferr != nil && prefixOK && !endsInLetter(in):
			// (The tokenizer reports a cut-off literal such as {tr as a valid prefix wherever it is.)
			t.Fatalf("input %q: closer rejects (%v) a valid prefix", in, ferr)
		}
	})
}

// endsInLetter reports whether b ends in a bare-token byte (letter, digit
// or number punctuation): where the tokenizer calls a cut-off literal or
// number a valid prefix whatever the grammar position.
func endsInLetter(b []byte) bool {
	c := b[len(b)-1]
	return 'a' <= c|0x20 && c|0x20 <= 'z' || '0' <= c && c <= '9' || c == '-' || c == '+' || c == '.'
}

func TestCloserExamples(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{``, ``},
		{`   `, ``},
		{`{`, `{}`},
		{`{"a"`, `{}`},
		{`{"a":`, `{}`},
		{`{"a":1`, `{}`},
		{`{"a":1,`, `{"a":1}`},
		{`{"a":1}`, `{"a":1}`},
		{`{"a":12 `, `{"a":12}`},
		{`{"a":"hel`, `{}`},
		{`{"a":"hel\`, `{}`},
		{`{"a":"hello"`, `{"a":"hello"}`},
		{`{"a":tru`, `{}`},
		{`{"a":true`, `{"a":true}`},
		{`{"a":[`, `{"a":[]}`},
		{`{"a":[1,2`, `{"a":[1]}`},
		{`{"a":[1,2,`, `{"a":[1,2]}`},
		{`{"a":[{"b":1},{"b"`, `{"a":[{"b":1},{}]}`},
		{`{"a":{"b":{"c":[`, `{"a":{"b":{"c":[]}}}`},
		{`{"a":-`, `{}`},
		{`{"a":1.`, `{}`},
		{`{"a": "é😀"`, `{"a": "é😀"}`},
		{`{"a":"x\u00`, `{}`},
		{`{"a":1} trailing`, `{"a":1}`},
		{"{\n  \"a\" :\n  [ 1 ,\n", "{\n  \"a\" :[ 1]}"},
	} {
		got, err := closePrefix(nil, tc.in)
		if err != nil {
			t.Errorf("%q: %v", tc.in, err)
		}
		if tc.in != "" && strings.TrimSpace(tc.in) != "" {
			// The output keeps the member text but not the whitespace between members.
			var a, b any
			if json.Unmarshal(got, &a) != nil || json.Unmarshal([]byte(tc.want), &b) != nil || !reflect.DeepEqual(a, b) {
				t.Errorf("close(%q) = %q, want %q", tc.in, got, tc.want)
			}
		} else if got != nil {
			t.Errorf("close(%q) = %q, want nothing", tc.in, got)
		}
	}
}

func TestCloserSchemaErrors(t *testing.T) {
	type in struct {
		Name string   `json:"name"`
		Age  int      `json:"age"`
		Tags []string `json:"tags"`
		Sub  *struct {
			X int `json:"x"`
		} `json:"sub"`
	}
	sch := schema.For[in]()
	for _, tc := range []struct{ in, wantErr string }{
		{`{"name":"a","age":3,"tags":["x"],"sub":{"x":1}}`, ""},
		{`{"extra":1}`, `"extra" is not in the schema`},
		{`{"sub":{"y":1}`, `"y" is not in the schema`},
		{`{"name":1`, `number where the schema wants string`},
		{`{"name":{`, `object where the schema wants string`},
		{`{"tags":{`, `object where the schema wants array`},
		{`{"tags":[1`, `number where the schema wants string`},
		{`{"age":1.5,`, `number 1.5 where the schema wants integer`},
		{`{"age":2.0,`, ""},
		{`{"age":null,"sub":null`, ""},
		{`[`, `array where the schema wants object`},
		{`{"tags":["a",]}`, `unexpected ']'`},
	} {
		_, err := closePrefix(sch, tc.in)
		switch {
		case tc.wantErr == "" && err != nil:
			t.Errorf("%q: %v", tc.in, err)
		case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
			t.Errorf("%q: error %v, want one containing %q", tc.in, err, tc.wantErr)
		}
	}
	for _, bad := range []string{`{"a" 1}`, `{"a":1,}`, `{"a":1 "b"`, `{"a":}`, `{1:2}`} {
		if _, err := closePrefix(nil, bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if _, err := closePrefix(jsontext.Value(`{"type":"object","additionalProperties":false,"properties":{"a":false}}`), `{"a":1`); err == nil {
		t.Error("a false property schema accepted a value")
	}
	if _, err := jsonshape.Parse(jsontext.Value(`{"$ref":"#/$defs/missing"}`)); err == nil {
		t.Error("a dangling $ref was accepted")
	}
}

// shapeOf parses a schema for newCloser, as newDriver does.
func shapeOf(t testing.TB, sch jsontext.Value) *jsonshape.Shape {
	t.Helper()
	if len(sch) == 0 {
		return nil
	}
	sh, err := jsonshape.Parse(sch)
	if err != nil {
		t.Fatal(err)
	}
	return sh
}

// closePrefix closes one document prefix in a single feed.
func closePrefix(schema jsontext.Value, prefix string) ([]byte, error) {
	var sh *jsonshape.Shape
	if len(schema) > 0 {
		var err error
		if sh, err = jsonshape.Parse(schema); err != nil {
			return nil, fmt.Errorf("object: schema: %w", err)
		}
	}
	c := newCloser(sh)
	if err := c.feed(prefix); err != nil {
		return nil, err
	}
	doc, _ := c.closed()
	return bytes.Clone(doc), nil
}

func TestCloserReset(t *testing.T) {
	c := newCloser(nil)
	c.feed(`{"a":1`)
	c.feed(`x`)
	if c.err == nil {
		t.Fatal("no error for {\"a\":1x")
	}
	c.reset()
	if err := c.feed(`{"b":[true`); err != nil {
		t.Fatal(err)
	}
	if doc, _ := c.closed(); string(doc) != `{"b":[true]}` {
		t.Fatalf("after reset: %q", doc)
	}
}
