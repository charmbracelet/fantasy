package schema

import (
	"cmp"
	"encoding/json/jsontext"
	"fmt"
	"reflect"
	"slices"
	"strings"
)

type field struct {
	name     string
	goName   string
	typ      reflect.Type
	index    []int
	hasName  bool
	required bool
	opts     opts
}

type structInfo struct {
	fields   []field
	required int
	fallback reflect.Type // embedded map or jsontext.Value catching unknown members
}

// structFields resolves t's JSON members the way encoding/json/v2 does:
// breadth-first over embedded structs, keeping the dominant field for
// each name, ordered by field index.
func structFields(root reflect.Type) (*structInfo, error) {
	type entry struct {
		typ   reflect.Type
		index []int
		visit bool
	}
	queue := []entry{{root, nil, true}}
	seen := map[reflect.Type]bool{root: true}
	var all []field
	var fallbacks []field
	for qi := 0; qi < len(queue); qi++ {
		qe := queue[qi]
		t := qe.typ
		for i := range t.NumField() {
			sf := t.Field(i)
			tag := sf.Tag.Get("json")
			if tag == "-" || (!sf.IsExported() && !sf.Anonymous) {
				continue
			}
			f := field{
				goName: sf.Name,
				typ:    sf.Type,
				index:  append(append(make([]int, 0, len(qe.index)+1), qe.index...), i),
			}
			flags, err := parseTag(&f, sf, tag)
			if err != nil {
				return nil, err
			}
			tf := sf.Type
			if tf.Kind() == reflect.Pointer {
				tf = tf.Elem()
			}
			embed := flags.embed
			if sf.Anonymous && !f.hasName {
				if tf.Kind() != reflect.Struct {
					if !sf.IsExported() {
						continue
					}
					return nil, fmt.Errorf("embedded field %v.%s of non-struct type needs a JSON name", t, sf.Name)
				}
				embed = true
			}
			if embed {
				if flags != (tagFlags{embed: flags.embed}) || f.opts != (opts{}) {
					return nil, fmt.Errorf("embedded field %v.%s cannot have options other than embed", t, sf.Name)
				}
				switch {
				case tf.Kind() == reflect.Struct:
					if qe.visit {
						queue = append(queue, entry{tf, f.index, !seen[tf]})
					}
					seen[tf] = true
				case tf == reflect.TypeFor[jsontext.Value]() || tf.Kind() == reflect.Map && tf.Key().Kind() == reflect.String:
					f.typ = tf
					fallbacks = append(fallbacks, f)
				default:
					return nil, fmt.Errorf("embed field %v.%s must be a struct, a map with string keys, or jsontext.Value", t, sf.Name)
				}
				continue
			}
			if !sf.IsExported() {
				continue
			}
			f.required = !flags.omitempty && !flags.omitzero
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

	info := &structInfo{fields: out}
	for _, f := range out {
		if f.required {
			info.required++
		}
	}
	if n := len(fallbacks); n == 1 || n > 1 && len(fallbacks[0].index) != len(fallbacks[1].index) {
		info.fallback = fallbacks[0].typ
	}
	return info, nil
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

type tagFlags struct {
	embed, omitempty, omitzero bool
}

// parseTag reads the json, description and enum tags into f.
func parseTag(f *field, sf reflect.StructField, tag string) (tagFlags, error) {
	var flags tagFlags
	f.name = sf.Name
	name, rest, _ := strings.Cut(tag, ",")
	if strings.HasPrefix(name, "'") {
		// Single-quoted names may hold commas; v2 allows them.
		end := strings.IndexByte(tag[1:], '\'')
		if end < 0 {
			return flags, fmt.Errorf("field %s has malformed json tag %q", sf.Name, tag)
		}
		name, rest = tag[1:end+1], strings.TrimPrefix(tag[end+2:], ",")
	}
	if name != "" {
		f.name, f.hasName = name, true
	}
	for rest != "" {
		var opt string
		opt, rest, _ = strings.Cut(rest, ",")
		switch {
		case opt == "embed":
			flags.embed = true
		case opt == "omitempty":
			flags.omitempty = true
		case opt == "omitzero":
			flags.omitzero = true
		case opt == "string":
			f.opts.str = true
		case strings.HasPrefix(opt, "format:"):
			// format must be last, so the remainder (commas and all) is its value.
			f.opts.format = strings.Trim(strings.TrimPrefix(opt, "format:")+cutPrefix(rest), "'")
			rest = ""
		}
	}
	f.opts.desc = sf.Tag.Get("description")
	f.opts.enum = sf.Tag.Get("enum")
	return flags, nil
}

func cutPrefix(rest string) string {
	if rest == "" {
		return ""
	}
	return "," + rest
}
