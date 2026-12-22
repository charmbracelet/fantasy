package jsonshape

import (
	"encoding/json/jsontext"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// TestEmptyMemberName: "" is a legal member name; naming the path of a
// problem at or below it panicked.
func TestEmptyMemberName(t *testing.T) {
	sh := mustParse(t, `{"type":"object","additionalProperties":{"type":"object","additionalProperties":{"type":"string"}}}`)
	for v, want := range map[string]string{
		`{"m":{"":{}}}`: `m."": expected string, got object`,
		`{"a":{"":1}}`:  `a."": expected string, got number`,
		`{"":1}`:        `"": expected object, got number`,
	} {
		err := sh.Check(jsontext.Value(v), "input")
		if err == nil || err.Error() != want {
			t.Errorf("%s: %v, want %s", v, err, want)
		}
	}
	req := mustParse(t, `{"type":"object","required":[""]}`)
	if err := req.Check(jsontext.Value(`{}`), "input"); err == nil || err.Error() != `input: missing required member(s) ""` {
		t.Errorf("missing empty name: %v", err)
	}
}

func checkNull(t *testing.T, schema, value string, ok bool) {
	t.Helper()
	err := mustParse(t, schema).Check(jsontext.Value(value), "input")
	if ok && err != nil {
		t.Errorf("%s: %s rejected: %v", schema, value, err)
	}
	if !ok && (err == nil || !strings.Contains(err.Error(), "must not be null")) {
		t.Errorf("%s: %s: %v, want a null rejection", schema, value, err)
	}
}

// TestRecursiveRefNull: whether a recursive $ref allows null is what its
// target says, not what the unfilled placeholder of the cycle did.
func TestRecursiveRefNull(t *testing.T) {
	const object = `{"$defs":{"A":{"type":"object","properties":{"child":{"anyOf":[{"$ref":"#/$defs/A"},{"type":"string"}]}},"required":["child"]}},"$ref":"#/$defs/A"}`
	checkNull(t, object, `{"child":null}`, false)
	checkNull(t, object, `{"child":{"child":null}}`, false)
	checkNull(t, object, `{"child":{"child":"x"}}`, true)

	const allOf = `{"$defs":{"A":{"type":"object","properties":{"child":{"allOf":[{"$ref":"#/$defs/A"}]}}}},"$ref":"#/$defs/A"}`
	checkNull(t, allOf, `{"child":null}`, false)

	const union = `{"$defs":{"A":{"anyOf":[{"$ref":"#/$defs/A"},{"type":"string"}]}},"$ref":"#/$defs/A"}`
	checkNull(t, union, `null`, false)

	// A nullable target is still nullable through the cycle.
	const nullable = `{"$defs":{"A":{"type":["object","null"],"properties":{"child":{"anyOf":[{"$ref":"#/$defs/A"},{"type":"string"}]}},"required":["child"]}},"$ref":"#/$defs/A"}`
	checkNull(t, nullable, `{"child":null}`, true)
	if err := mustParse(t, nullable).Check(jsontext.Value(`{}`), "input"); err != nil {
		t.Errorf("omitted nullable member: %v", err)
	}

	// The null that grounds a mutual recursion may be found last.
	const mutual = `{"$defs":{
		"A":{"anyOf":[{"type":"object","properties":{"b":{"$ref":"#/$defs/B"}}},{"type":"null"}]},
		"B":{"anyOf":[{"$ref":"#/$defs/A"},{"type":"string"}]}
	},"$ref":"#/$defs/A"}`
	checkNull(t, mutual, `{"b":null}`, true)
}

// TestTypedAnyOfNull: an alternative that names no type allows null by
// itself, but cannot widen the type the schema declares beside it.
func TestTypedAnyOfNull(t *testing.T) {
	const alts = `"anyOf":[{"required":["a"]},{"required":["b"]}]`
	for _, schema := range []string{
		`{"type":"object",` + alts + `}`,
		`{` + alts + `,"type":"object"}`,
		`{"type":"object","anyOf":[true]}`,
		`{"type":"object","anyOf":[{"type":"null"},{"required":["a"]}]}`,
		`{"$defs":{"A":{"type":"object",` + alts + `}},"$ref":"#/$defs/A"}`,
	} {
		checkNull(t, schema, `null`, false)
	}
	checkNull(t, `{"type":["object","null"],`+alts+`}`, `null`, true)
	checkNull(t, `{`+alts+`}`, `null`, true)

	// Nor does it make a required member omittable.
	sh := mustParse(t, `{"type":"object","properties":{"o":{"type":"object",`+alts+`}},"required":["o"]}`)
	checkNull(t, `{"type":"object","properties":{"o":{"type":"object",`+alts+`}}}`, `{"o":null}`, false)
	if err := sh.Check(jsontext.Value(`{}`), "input"); err == nil {
		t.Error("a required member was omitted")
	}
}

// TestPureRefCycle: a loop of $refs alone constrains nothing.
func TestPureRefCycle(t *testing.T) {
	for _, schema := range []string{
		`{"$defs":{"A":{"$ref":"#/$defs/A"}},"$ref":"#/$defs/A"}`,
		`{"$defs":{"A":{"$ref":"#/$defs/B"},"B":{"$ref":"#/$defs/A"}},"$ref":"#/$defs/A"}`,
		`{"$ref":"#"}`,
	} {
		sh := mustParse(t, schema)
		for _, v := range []string{`null`, `1`, `{"a":[null]}`} {
			if err := sh.Check(jsontext.Value(v), "input"); err != nil {
				t.Errorf("%s: %s rejected: %v", schema, v, err)
			}
		}
	}
}

// TestRefToRefKeepsTarget: a def that only names a def still being built
// used to copy its empty placeholder and lose every constraint.
func TestRefToRefKeepsTarget(t *testing.T) {
	sh := mustParse(t, `{"$defs":{
		"A":{"type":"object","properties":{"b":{"$ref":"#/$defs/B"}}},
		"B":{"$ref":"#/$defs/A"}
	},"$ref":"#/$defs/A"}`)
	if err := sh.Check(jsontext.Value(`{"b":1}`), "input"); err == nil {
		t.Error("a number was accepted where the schema wants an object")
	}
	if err := sh.Check(jsontext.Value(`{"b":{"b":{}}}`), "input"); err != nil {
		t.Error(err)
	}
}

// TestAnyOfNullOrder: a null alternative makes a required member
// omittable wherever it stands in anyOf.
func TestAnyOfNullOrder(t *testing.T) {
	for _, alts := range []string{
		`{"type":"string"},{"type":"integer"},{"type":"null"}`,
		`{"type":"null"},{"type":"string"},{"type":"integer"}`,
		`{"type":"string"},{"type":"null"},{"type":"integer"}`,
	} {
		sh := mustParse(t, `{"type":"object","properties":{"a":{"anyOf":[`+alts+`]}},"required":["a"]}`)
		for _, v := range []string{`{}`, `{"a":null}`, `{"a":1}`, `{"a":"x"}`} {
			if err := sh.Check(jsontext.Value(v), "input"); err != nil {
				t.Errorf("[%s] %s: %v", alts, v, err)
			}
		}
	}
}

// TestDuplicateRequired: a name listed twice is required once.
func TestDuplicateRequired(t *testing.T) {
	sh := mustParse(t, `{"type":"object","properties":{"a":{"type":"string"}},"required":["a","b","a"]}`)
	if err := sh.Check(jsontext.Value(`{"a":"x","b":1}`), "input"); err != nil {
		t.Error(err)
	}
	if !slices.Equal(sh.required, []string{"a", "b"}) {
		t.Errorf("required %q", sh.required)
	}
	if err := sh.Check(jsontext.Value(`{}`), "input"); err == nil || err.Error() != `input: missing required member(s) a, b` {
		t.Errorf("missing: %v", err)
	}
}

func TestAnyOfForbidsNull(t *testing.T) {
	sh := mustParse(t, `{"type":"object","properties":{"x":{"type":["string","null"],"anyOf":[{"type":"string"}]}},"required":["x"]}`)
	for _, v := range []string{`{"x":null}`, `{}`} {
		if err := sh.Check(jsontext.Value(v), "input"); err == nil {
			t.Errorf("%s was accepted when anyOf forbids null", v)
		}
	}
	if err := sh.Check(jsontext.Value(`{"x":"ok"}`), "input"); err != nil {
		t.Error(err)
	}
}

func TestAdditionalPropertiesWithSingleAnyOf(t *testing.T) {
	sh := mustParse(t, `{"type":"object","additionalProperties":false,"anyOf":[{"type":"object","required":["a"]}]}`)
	if err := sh.Check(jsontext.Value(`{"a":1,"zzz":2}`), "input"); err == nil {
		t.Error("unknown member zzz was accepted despite additionalProperties:false")
	}
}

func TestManyDefsLinear(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"$defs":{`)
	const n = 2000
	for i := range n {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `"d%d":{"type":"object","properties":{"next":{"$ref":"#/$defs/d%d"}}}`, i, (i+1)%n)
	}
	b.WriteString(`},"$ref":"#/$defs/d0"}`)
	if _, err := Parse(jsontext.Value(b.String())); err != nil {
		t.Fatal(err)
	}
}
