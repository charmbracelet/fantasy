package bench

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"charm.land/fantasy/v2/benchmarks/libs"
	bf "charm.land/fantasy/v2/internal/benchfixture"
)

// Request returns the body l sends for the 1.8 MB conversation.
func Request(l libs.Lib) ([]byte, error) {
	rt := &Capture{API: l.API, Reply: bf.Tiny(l.API).Body(), Keep: true}
	c := l.New("http://fake.invalid", &http.Client{Transport: rt})
	if _, err := c.Send(context.Background(), build(c, bf.Big()), nil); err != nil {
		return nil, err
	}
	return bytes.Clone(rt.Body.Bytes()), nil
}

// Diff lists the JSON paths where a and b differ semantically (key order
// and whitespace ignored), with array indices folded to [*].
func Diff(a, b []byte) ([]string, error) {
	var x, y any
	if err := json.Unmarshal(a, &x); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &y); err != nil {
		return nil, err
	}
	return diffValues(x, y), nil
}

func diffValues(x, y any) []string {
	seen := map[string]bool{}
	diff("$", x, y, seen)
	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

// fold replaces array indices in path with [*].
func fold(path string) string {
	var b strings.Builder
	for {
		i := strings.IndexByte(path, '[')
		if i < 0 {
			return b.String() + path
		}
		j := strings.IndexByte(path[i:], ']')
		b.WriteString(path[:i] + "[*]")
		path = path[i+j+1:]
	}
}

func diff(path string, x, y any, out map[string]bool) {
	add := func(what string) { out[fold(path)+": "+what] = true }
	switch xv := x.(type) {
	case map[string]any:
		yv, ok := y.(map[string]any)
		if !ok {
			add(fmt.Sprintf("object vs %s", short(y)))
			return
		}
		for k, v := range xv {
			if w, ok := yv[k]; ok {
				diff(path+"."+k, v, w, out)
			} else {
				out[fold(path+"."+k)+": only in reference ("+short(v)+")"] = true
			}
		}
		for k, w := range yv {
			if _, ok := xv[k]; !ok {
				out[fold(path+"."+k)+": extra ("+short(w)+")"] = true
			}
		}
	case []any:
		yv, ok := y.([]any)
		if !ok {
			add(fmt.Sprintf("array vs %s", short(y)))
			return
		}
		if len(xv) != len(yv) {
			add(fmt.Sprintf("length %d vs %d", len(xv), len(yv)))
			return
		}
		for i := range xv {
			diff(fmt.Sprintf("%s[%d]", path, i), xv[i], yv[i], out)
		}
	default:
		if !reflect.DeepEqual(x, y) {
			add(short(x) + " vs " + short(y))
		}
	}
}

func short(v any) string {
	b, _ := json.Marshal(v)
	s := string(b)
	if len(s) > 40 {
		s = s[:37] + "..."
	}
	return s
}

// CheckStream streams spec through l over loopback (trickled when
// trickle is set) and compares the assembled result with spec.Want, which
// the fixture computes from its own inputs.
func CheckStream(l libs.Lib, spec bf.Spec, trickle bool) error {
	srv := Server(l.API, spec.Frames(), trickle)
	defer srv.Close()
	c := l.New(srv.URL, srv.Client())
	got, err := c.Send(context.Background(), build(c, bf.Small()), nil)
	if err != nil {
		return err
	}
	want := spec.Want()
	if l.Role == libs.RoleV1 && l.API == bf.Responses {
		// v1 emits a "\n" reasoning delta at every
		// response.reasoning_summary_part.added, the first included; the
		// fixtures stream one summary part, so that is one leading byte.
		got.Reasoning = strings.TrimPrefix(got.Reasoning, "\n")
	}
	var errs []string
	if got.Text != want.Text {
		errs = append(errs, fmt.Sprintf("text: %d bytes, want %d", len(got.Text), len(want.Text)))
	}
	if got.Reasoning != want.Reasoning {
		errs = append(errs, fmt.Sprintf("reasoning: %d bytes, want %d", len(got.Reasoning), len(want.Reasoning)))
	}
	if len(got.Calls) != len(want.Calls) {
		errs = append(errs, fmt.Sprintf("%d tool calls, want %d", len(got.Calls), len(want.Calls)))
	} else {
		for i, g := range got.Calls {
			w := want.Calls[i]
			d, err := Diff([]byte(w.Args), []byte(g.Args))
			if g.ID != w.ID || g.Name != w.Name || err != nil || len(d) > 0 {
				errs = append(errs, fmt.Sprintf("tool call %d: %s %s (%d bytes) differs from %s %s (%d bytes)", i, g.ID, g.Name, len(g.Args), w.ID, w.Name, len(w.Args)))
			}
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return nil
}
