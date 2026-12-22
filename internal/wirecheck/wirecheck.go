// Package wirecheck holds the test checks the api packages and adapters
// share: the request-body checks in-repo conformance targets add through
// conformance.Target.CheckRequests, assertions that need to know a wire
// format, which the generic suite does not; and Options.
package wirecheck

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"reflect"
	"strconv"
	"testing"

	"charm.land/fantasy/v2/fantasytest/conformance"
)

// Default checks what every in-repo API puts on the wire: the output
// schema as json_schema (chat completions, Responses, Messages,
// Converse) or responseJsonSchema (generateContent).
func Default(t *testing.T, scenario string, bodies [][]byte) {
	if scenario == conformance.ScenarioStructuredOutput && !bytes.Contains(bodies[0], []byte(`"json_schema"`)) && !bytes.Contains(bodies[0], []byte(`"responseJsonSchema"`)) {
		t.Errorf("request lacks the output schema")
	}
}

// Anthropic adds Messages' explicit cache breakpoints to Default: every
// cache scenario request marks the last system and tool entries with
// cache_control.
func Anthropic(t *testing.T, scenario string, bodies [][]byte) {
	Default(t, scenario, bodies)
	if scenario != conformance.ScenarioCache {
		return
	}
	for i, b := range bodies {
		var w struct {
			System []struct {
				CacheControl jsontext.Value `json:"cache_control"`
			} `json:"system"`
			Tools []struct {
				CacheControl jsontext.Value `json:"cache_control"`
			} `json:"tools"`
		}
		if err := json.Unmarshal(b, &w); err != nil || len(w.System) == 0 || len(w.Tools) == 0 ||
			w.System[len(w.System)-1].CacheControl == nil || w.Tools[len(w.Tools)-1].CacheControl == nil {
			t.Errorf("request %d lacks cache_control on system and tools (%v)", i, err)
		}
	}
}

// Options checks resolve, a package's overlay of a request's own options on
// the client's defaults (see internal/wire.Options), one field of E at a
// time, so a field added to E and forgotten there fails: a field only the
// defaults set is kept, and one both set is the request's.
func Options[E any](t *testing.T, resolve func(own, defaults *E) *E) {
	t.Helper()
	typ := reflect.TypeFor[E]()
	for i := range typ.NumField() {
		name := typ.Field(i).Name
		with := func(n int) (*E, any) {
			e := new(E)
			f := reflect.ValueOf(e).Elem().Field(i)
			f.Set(sample(t, f.Type(), n))
			return e, f.Interface()
		}
		field := func(e *E) any { return reflect.ValueOf(e).Elem().Field(i).Interface() }
		client, want := with(1)
		same := reflect.DeepEqual
		if typ.Field(i).Type.Kind() == reflect.Pointer { // equal values, told apart by address
			same = func(a, b any) bool { return a == b }
		}
		if got := field(resolve(new(E), client)); !same(got, want) {
			t.Errorf("%s: a request that leaves it zero gets %v, want the client's %v", name, got, want)
		}
		own, want := with(2)
		if got := field(resolve(own, client)); !same(got, want) {
			t.Errorf("%s: a request that sets it gets %v, want its own %v", name, got, want)
		}
	}
}

// sample is a non-zero value of typ, a different one for each n (a bool has
// only one).
func sample(t *testing.T, typ reflect.Type, n int) reflect.Value {
	v := reflect.New(typ).Elem()
	switch typ.Kind() {
	case reflect.Bool:
		v.SetBool(true)
	case reflect.String:
		v.SetString(strconv.Itoa(n))
	case reflect.Int:
		v.SetInt(int64(n))
	case reflect.Pointer:
		v.Set(reflect.New(typ.Elem()))
	case reflect.Slice:
		v.Set(reflect.MakeSlice(typ, n, n))
	case reflect.Map:
		v.Set(reflect.ValueOf(map[string]jsontext.Value{"k": jsontext.Value(strconv.Itoa(n))}))
	default:
		t.Fatalf("no sample of %v", typ)
	}
	return v
}
