package object

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// decode strictly decodes one JSON value into out: members the target
// does not have are errors, as in the agent's tool inputs. A
// *jsontext.Value takes the bytes as they are.
func decode(v jsontext.Value, out any) error {
	if p, ok := out.(*jsontext.Value); ok {
		*p = slices.Clone(v)
		return nil
	}
	if err := json.Unmarshal(v, out, json.RejectUnknownMembers(true)); err != nil {
		return fmt.Errorf("decode: %w", err)
	}
	return nil
}

// check validates v against the schema what encoding/json cannot say on
// its own, with the rules of the agent's tool input validation: every
// required member present at every level, a null only where the schema
// allows one, kinds that match, and no member a closed schema does not
// list. It reports the first problem, naming its path.
func (s *shape) check(v jsontext.Value) error {
	var p path
	return s.walk(bytes.TrimSpace(v), &p)
}

// path is the member and index names from the root to the value being
// checked.
type path []string

func (p path) String() string {
	if len(p) == 0 {
		return "the object"
	}
	var b strings.Builder
	for i, e := range p {
		if i > 0 && e[0] != '[' {
			b.WriteByte('.')
		}
		b.WriteString(e)
	}
	return b.String()
}

func (s *shape) walk(v jsontext.Value, p *path) error {
	if s == nil {
		return nil
	}
	if s.never {
		return fmt.Errorf("%s: the schema allows no value here", p)
	}
	k := kindOf(v[0])
	if k == kNull {
		if !s.nullable {
			return fmt.Errorf("%s must not be null", p)
		}
		return nil
	}
	if !s.kinds.accepts(k) {
		return fmt.Errorf("%s: expected %s, got %s", p, s.kinds, k)
	}
	if k == kNumber && s.kinds != 0 && s.kinds&kNumber == 0 && !validIntegral(v) {
		return fmt.Errorf("%s: expected integer, got %s", p, v)
	}
	if len(s.anyOf) > 0 {
		var first error
		ok := false
		for _, alt := range s.anyOf {
			if alt.kinds != 0 && !alt.kinds.accepts(k) {
				continue
			}
			err := alt.walk(v, p)
			if err == nil {
				ok = true
				break
			}
			first = cmpErr(first, err)
		}
		if !ok {
			if first == nil {
				first = fmt.Errorf("%s does not match any allowed form", p)
			}
			return first
		}
	}
	for _, alt := range s.allOf {
		if err := alt.walk(v, p); err != nil {
			return err
		}
	}
	switch k {
	case kObject:
		return s.walkObject(v, p)
	case kArray:
		if s.items == nil {
			return nil
		}
		var elems []jsontext.Value
		if err := json.Unmarshal(v, &elems); err != nil {
			return err
		}
		for i, e := range elems {
			*p = append(*p, fmt.Sprintf("[%d]", i))
			err := s.items.walk(bytes.TrimSpace(e), p)
			*p = (*p)[:len(*p)-1]
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func cmpErr(first, err error) error {
	if first != nil {
		return first
	}
	return err
}

func (s *shape) walkObject(v jsontext.Value, p *path) error {
	var members map[string]jsontext.Value
	if err := json.Unmarshal(v, &members); err != nil {
		return err
	}
	var missing []string
	for _, name := range s.required {
		if _, ok := members[name]; !ok {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("%s: missing required member(s) %s", p, strings.Join(missing, ", "))
	}
	for _, name := range slices.Sorted(maps.Keys(members)) {
		child, ok := s.member([]byte(name))
		if !ok {
			return fmt.Errorf("%s: unknown member %q", p, name)
		}
		*p = append(*p, name)
		err := child.walk(bytes.TrimSpace(members[name]), p)
		*p = (*p)[:len(*p)-1]
		if err != nil {
			return err
		}
	}
	return nil
}

var errNotJSON = errors.New("reply is not one valid JSON value")
