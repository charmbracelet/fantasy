package object

import (
	"encoding/json/v2"
	"math"
	"math/rand/v2"
	"testing"
)

// okProfile is the oracle for what Generate[profile] accepts, written
// from the type definition on the decoded tree: every member present,
// no member besides them, the Go kinds, an integral number for an int,
// and no null anywhere (a null is a model typo, not a zero value).
func okProfile(tree any) bool {
	m, ok := tree.(map[string]any)
	if !ok || len(m) != 6 {
		return false
	}
	str := func(v any) bool { _, ok := v.(string); return ok }
	addr := func(v any) bool {
		a, ok := v.(map[string]any)
		return ok && len(a) == 2 && str(a["street"]) && str(a["zip"])
	}
	f, isNum := m["age"].(float64)
	_, isBool := m["active"].(bool)
	tags, isTags := m["tags"].([]any)
	visited, isVisited := m["visited"].([]any)
	if !str(m["name"]) || !isNum || f != math.Trunc(f) || !isBool || !isTags || !isVisited || !addr(m["home"]) {
		return false
	}
	for _, t := range tags {
		if !str(t) {
			return false
		}
	}
	for _, v := range visited {
		if !addr(v) {
			return false
		}
	}
	return true
}

// node is a value in a tree with a way to replace it, and to delete it
// when it is an object member.
type node struct {
	set func(any)
	del func() // nil for the root and for array elements
	obj map[string]any
}

func collect(v any, set func(any), del func(), out *[]node) {
	x, _ := v.(map[string]any)
	*out = append(*out, node{set, del, x})
	switch x := v.(type) {
	case map[string]any:
		for k := range x {
			collect(x[k], func(n any) { x[k] = n }, func() { delete(x, k) }, out)
		}
	case []any:
		for i := range x {
			collect(x[i], func(n any) { x[i] = n }, nil, out)
		}
	}
}

// fresh returns a new value of some kind: the mutations must not share
// containers.
func fresh(r *rand.Rand) any {
	switch r.IntN(11) {
	case 0:
		return nil
	case 1:
		return "s"
	case 2:
		return 7.0
	case 3:
		return 1.5
	case 4:
		return true
	case 5:
		return []any{}
	case 6:
		return map[string]any{}
	case 7:
		return []any{"a"}
	case 8:
		return []any{nil}
	case 9:
		return map[string]any{"street": "x", "zip": "y"}
	}
	return false
}

// FuzzAcceptDifferential mutates a valid profile (replace a value by one
// of another kind, add an unknown member, delete a member) and requires
// Generate to accept exactly what the oracle accepts, for the schema
// derived from the type.
func FuzzAcceptDifferential(f *testing.F) {
	for i := range uint64(60) {
		f.Add(i)
	}
	f.Fuzz(func(t *testing.T, seed uint64) {
		r := rand.New(rand.NewPCG(seed, 5))
		var tree any
		if err := json.Unmarshal([]byte(profileJSON), &tree); err != nil {
			t.Fatal(err)
		}
		for range r.IntN(4) {
			var ns []node
			collect(tree, func(n any) { tree = n }, nil, &ns)
			n := ns[r.IntN(len(ns))]
			switch op := r.IntN(3); {
			case op == 0:
				n.set(fresh(r))
			case op == 1 && n.obj != nil:
				n.obj["extra"] = fresh(r)
			case n.del != nil:
				n.del()
			}
		}
		reply, err := json.Marshal(tree, json.Deterministic(true))
		if err != nil {
			t.Fatal(err)
		}
		res, gerr := Generate[profile](t.Context(), newFake(textTurn(string(reply))), Call{Request: template(), Mode: ModeNative})
		if want := okProfile(tree); (gerr == nil) != want {
			t.Fatalf("reply %s: oracle accepts = %v, Generate: %v", reply, want, gerr)
		}
		if gerr == nil && string(res.Raw) != string(reply) {
			t.Fatalf("Raw %q != reply %q", res.Raw, reply)
		}
	})
}
