package schema

import (
	"cmp"
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// field is a struct member as encoding/json/v2 sees it.
type field struct {
	name     string
	goName   string
	typ      reflect.Type
	index    []int
	hasName  bool
	required bool
	str      bool
	desc     string
	enum     string
	via      string // unexported embedded pointer the field is promoted through
}

// structFields lists root's JSON members the way encoding/json/v2 does:
// breadth-first over embedded structs, keeping the dominant field for
// each name, in field-index order. It also returns the dominant embedded
// map or jsontext.Value that catches unknown members, if any. The caller
// has already let v2 reject invalid tags, conflicting names and bad
// embeds, so only valid structs get here.
func structFields(root reflect.Type) ([]field, reflect.Type, error) {
	type entry struct {
		typ   reflect.Type
		index []int
		visit bool
		via   string
	}
	queue := []entry{{typ: root, visit: true}}
	seen := map[reflect.Type]bool{root: true}
	all := make([]field, 0, root.NumField())
	var fallbacks []field
	for qi := 0; qi < len(queue); qi++ {
		qe := queue[qi]
		for i := range qe.typ.NumField() {
			sf := qe.typ.Field(i)
			tag := sf.Tag.Get("json")
			if tag == "-" || !sf.IsExported() && !sf.Anonymous {
				continue
			}
			f, embed, err := parseField(sf, tag)
			if err != nil {
				return nil, nil, fmt.Errorf("%v field %s: %w", qe.typ, sf.Name, err)
			}
			f.index = sf.Index
			if qe.index != nil {
				f.index = append(slices.Clip(qe.index), i)
			}
			tf := sf.Type
			if tf.Kind() == reflect.Pointer && tf.Name() == "" {
				tf = tf.Elem()
			}
			if embed || sf.Anonymous && !f.hasName {
				if tf.Kind() != reflect.Struct {
					f.typ = tf
					fallbacks = append(fallbacks, f)
					continue
				}
				via := qe.via
				if !sf.IsExported() && sf.Type.Kind() == reflect.Pointer {
					via = sf.Name
				}
				if qe.visit {
					queue = append(queue, entry{tf, f.index, !seen[tf], via})
				}
				seen[tf] = true
				continue
			}
			if !sf.IsExported() && sf.Type.Kind() == reflect.Pointer {
				// v2 accepts the tag but cannot allocate the pointer.
				return nil, nil, fmt.Errorf("%v field %s is a pointer to an unexported struct, which encoding/json/v2 cannot allocate", qe.typ, sf.Name)
			}
			f.via = qe.via
			all = append(all, f)
		}
	}

	// Keep one field per name: the shallowest, then the one with a tag.
	slices.SortStableFunc(all, func(x, y field) int {
		return cmp.Or(strings.Compare(x.name, y.name),
			cmp.Compare(len(x.index), len(y.index)),
			boolCmp(!x.hasName, !y.hasName))
	})
	out := all[:0]
	for len(all) > 0 {
		n := 1
		for n < len(all) && all[n].name == all[0].name {
			n++
		}
		if n == 1 || len(all[0].index) != len(all[1].index) || all[0].hasName != all[1].hasName {
			out = append(out, all[0])
		}
		all = all[n:]
	}
	slices.SortFunc(out, func(x, y field) int { return slices.Compare(x.index, y.index) })
	for _, f := range out {
		if f.via != "" {
			return nil, nil, fmt.Errorf("%v field %s is promoted through embedded pointer %s to an unexported struct, which encoding/json/v2 cannot allocate", root, f.goName, f.via)
		}
	}

	var fallback reflect.Type
	if n := len(fallbacks); n == 1 || n > 1 && len(fallbacks[0].index) != len(fallbacks[1].index) {
		fallback = fallbacks[0].typ
	}
	return out, fallback, nil
}

func boolCmp(x, y bool) int {
	switch {
	case x == y:
		return 0
	case x:
		return 1
	}
	return -1
}

// parseField reads a json tag v2 has already accepted. Go 1.27 rejects
// quoted names and options, so the grammar is just name(,option)*. v2
// ignores options it does not know; the two that other packages use for
// what v2 calls embed are refused, or the schema would not be what was
// meant. An anonymous field without a name is embedded either way, so
// there they change nothing and pass.
func parseField(sf reflect.StructField, tag string) (f field, embed bool, err error) {
	f = field{name: sf.Name, goName: sf.Name, typ: sf.Type, required: true}
	name, opts, _ := strings.Cut(tag, ",")
	if name != "" {
		f.name, f.hasName = name, true
	}
	for opt := range strings.SplitSeq(opts, ",") {
		switch opt {
		case "embed":
			embed = true
		case "omitempty", "omitzero":
			f.required = false
		case "string":
			f.str = true
		case "inline", "unknown":
			if !sf.Anonymous || f.hasName {
				return f, false, fmt.Errorf("encoding/json/v2 ignores the json tag option %q; use `embed`", opt)
			}
		}
	}
	f.desc = sf.Tag.Get("description")
	f.enum = sf.Tag.Get("enum")
	return f, embed, nil
}
