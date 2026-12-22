package jsonshape

import (
	"encoding/json/jsontext"
	"runtime"
	"strings"
	"testing"
	"time"
)

func mustParse(t *testing.T, schema string) *Shape {
	t.Helper()
	sh, err := Parse(jsontext.Value(schema))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return sh
}

// recursiveUnionSchema is E = Add | Mul | integer where Add and Mul are
// both binary objects whose children are E. Exploring both alternatives
// for one invalid value takes exponential time without a work budget.
const recursiveUnionSchema = `{
	"$defs": {
		"E": {
			"anyOf": [
				{"type":"object","properties":{"a":{"$ref":"#/$defs/E"},"b":{"$ref":"#/$defs/E"}},"required":["a","b"],"additionalProperties":false},
				{"type":"object","properties":{"a":{"$ref":"#/$defs/E"},"b":{"$ref":"#/$defs/E"}},"required":["a","b"],"additionalProperties":false},
				{"type":"integer"}
			]
		}
	},
	"$ref": "#/$defs/E"
}`

func deepUnionValue(depth int) jsontext.Value {
	v := `"x"` // invalid leaf: forces every branch to be tried
	for range depth {
		v = `{"a":` + v + `,"b":0}`
	}
	return jsontext.Value(v)
}

// TestRecursiveUnionDepth25: a recursive union at depth 25 is aborted by
// the work budget instead of exploring exponentially many branches.
func TestRecursiveUnionDepth25(t *testing.T) {
	sh := mustParse(t, recursiveUnionSchema)
	v := deepUnionValue(25)
	start := time.Now()
	err := sh.Check(v, "input")
	d := time.Since(start)
	if err == nil {
		t.Fatal("invalid deep value was accepted")
	}
	if d > 100*time.Millisecond {
		t.Fatalf("depth 25 recursive union took %v, want <10ms", d)
	}
}

// TestBudgetAbortIsNotBranchMismatch: exhausting the budget inside one
// anyOf branch aborts the whole check instead of falling through to an
// unconstrained alternative that would accept the value.
func TestBudgetAbortIsNotBranchMismatch(t *testing.T) {
	sh := mustParse(t, `{"anyOf":[{"type":"array","items":{"type":"integer"}},{}]}`)
	v := jsontext.Value("[" + strings.Repeat("0,", maxCheckSteps) + "0]")
	if err := sh.Check(v, "input"); err != errCheckLimit {
		t.Fatalf("Check = %v, want errCheckLimit", err)
	}
}

// TestRecursiveUnionStillChecks: remembering visits keeps results and
// messages right: valid trees pass, a bad leaf is named, and equal values
// at different places are judged separately.
func TestRecursiveUnionStillChecks(t *testing.T) {
	sh := mustParse(t, recursiveUnionSchema)
	for _, ok := range []string{`1`, `{"a":1,"b":{"a":2,"b":3}}`} {
		if err := sh.Check(jsontext.Value(ok), "input"); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{`"x"`, `{"a":1,"b":{"a":2,"b":"x"}}`, `{"a":{"a":1,"b":1},"b":{"a":1}}`} {
		if err := sh.Check(jsontext.Value(bad), "input"); err == nil {
			t.Errorf("%s: accepted", bad)
		}
	}
	all := mustParse(t, `{"type":"array","items":{"allOf":[{"type":"object","required":["a"]}]}}`)
	err := all.Check(jsontext.Value(`[{"a":1},{}]`), "input")
	if err == nil || !strings.Contains(err.Error(), "[1]") {
		t.Errorf("second element: %v", err)
	}
}

// TestLargeUnionArrayAccepted: the budget does not reject a large, valid
// array of nullable objects, however deep it sits.
func TestLargeUnionArrayAccepted(t *testing.T) {
	sh := mustParse(t, `{"type":"object","properties":{"a":{"type":"object","properties":{"b":{"type":"array","items":{"anyOf":[{"type":"object","properties":{"n":{"anyOf":[{"type":"integer"},{"type":"null"}]}}},{"type":"null"}]}}}}}}`)
	v := jsontext.Value(`{"a":{"b":[` + strings.Repeat(`{"n":1},`, 50_000) + `null]}}`)
	if err := sh.Check(v, "input"); err != nil {
		t.Fatal(err)
	}
}

// TestDepthLimitIsNotBranchMismatch: exceeding maxCheckDepth also aborts
// the walk rather than letting another anyOf branch succeed.
func TestDepthLimitIsNotBranchMismatch(t *testing.T) {
	sh := mustParse(t, `{
		"$defs": {
			"N": {
				"anyOf": [
					{"type":"object","properties":{"next":{"$ref":"#/$defs/N"}},"required":["next"],"additionalProperties":false},
					{}
				]
			}
		},
		"anyOf": [
			{"$ref": "#/$defs/N"},
			{}
		]
	}`)
	v := jsontext.Value(`0`)
	for range maxCheckDepth + 10 {
		v = jsontext.Value(`{"next":` + string(v) + `}`)
	}
	start := time.Now()
	err := sh.Check(v, "input")
	if err == nil {
		t.Fatal("depth limit was masked by an open alternative")
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("depth limit took %v", d)
	}
}

// TestParseDeepItemsRejected: a deeply nested items schema fails cleanly
// with bounded memory instead of copying the remaining schema at every
// level (O(depth * size)).
func TestParseDeepItemsRejected(t *testing.T) {
	const depth = 4000
	var b strings.Builder
	for range depth {
		b.WriteString(`{"items":`)
	}
	b.WriteString(`{"type":"string"}`)
	for range depth {
		b.WriteByte('}')
	}
	raw := jsontext.Value(b.String())

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	start := time.Now()
	_, err := Parse(raw)
	d := time.Since(start)
	runtime.ReadMemStats(&after)
	alloc := after.TotalAlloc - before.TotalAlloc
	if err == nil {
		t.Fatal("4000-nested items schema was accepted")
	}
	if !strings.Contains(err.Error(), "deep") && !strings.Contains(err.Error(), "recursive") {
		t.Fatalf("err %v does not name depth", err)
	}
	if alloc > 2<<20 {
		t.Fatalf("Parse allocated %d KiB for a rejected deep schema, want tiny memory", alloc>>10)
	}
	if d > 500*time.Millisecond {
		t.Fatalf("Parse took %v", d)
	}
}

// TestParseDepthEveryKeyword: the depth cap holds through every keyword
// that nests a schema.
func TestParseDepthEveryKeyword(t *testing.T) {
	for _, open := range []string{`{"items":`, `{"additionalProperties":`, `{"properties":{"a":`, `{"anyOf":[`, `{"allOf":[`} {
		end := "}"
		switch {
		case strings.HasSuffix(open, `"a":`):
			end = "}}"
		case strings.HasSuffix(open, "["):
			end = "]}"
		}
		raw := strings.Repeat(open, 200) + `true` + strings.Repeat(end, 200)
		if _, err := Parse(jsontext.Value(raw)); err == nil || !strings.Contains(err.Error(), "too deeply") {
			t.Errorf("%s: %v", open, err)
		}
		raw = strings.Repeat(open, 50) + `true` + strings.Repeat(end, 50)
		if _, err := Parse(jsontext.Value(raw)); err != nil {
			t.Errorf("%s, 50 deep: %v", open, err)
		}
	}
}

// TestPatternPropertiesOpen: an object with patternProperties is open
// even when additionalProperties is false, so matching members are not
// rejected as unknown.
func TestPatternPropertiesOpen(t *testing.T) {
	sh := mustParse(t, `{
		"type":"object",
		"properties":{"known":{"type":"string"}},
		"patternProperties":{"^x-":{"type":"string"}},
		"additionalProperties":false
	}`)
	if err := sh.Check(jsontext.Value(`{"known":"a","x-extra":"b"}`), "input"); err != nil {
		t.Fatalf("patternProperties member rejected: %v", err)
	}
	if err := sh.Check(jsontext.Value(`{"known":1}`), "input"); err == nil {
		t.Fatal("bad known member accepted")
	}
}

// TestPrefixItemsSkipsItems: with prefixItems present, items: false is a
// closed tuple, not a rule that no element may exist; validation must not
// apply items to the prefix elements.
func TestPrefixItemsSkipsItems(t *testing.T) {
	sh := mustParse(t, `{
		"type":"array",
		"prefixItems":[{"type":"string"},{"type":"integer"}],
		"items":false
	}`)
	if err := sh.Check(jsontext.Value(`["a",1]`), "input"); err != nil {
		t.Fatalf("valid tuple rejected: %v", err)
	}
	if sh.Elem() != nil {
		t.Fatal("Elem returned the items schema despite prefixItems")
	}
}
