package object

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"slices"
	"strings"
)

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
			if first == nil {
				first = err
			}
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
		d := jsontext.NewDecoder(bytes.NewReader(v))
		d.ReadToken()
		for i := 0; d.PeekKind() != ']'; i++ {
			e, err := d.ReadValue()
			if err != nil {
				return err
			}
			*p = append(*p, fmt.Sprintf("[%d]", i))
			err = s.items.walk(e, p)
			*p = (*p)[:len(*p)-1]
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *shape) walkObject(v jsontext.Value, p *path) error {
	if len(s.required) > 0 {
		seen := make([]bool, len(s.required))
		d := jsontext.NewDecoder(bytes.NewReader(v))
		d.ReadToken()
		for d.PeekKind() != '}' {
			tok, err := d.ReadToken()
			if err != nil {
				return errNotJSON
			}
			name := tok.String() // before the next read voids the token
			if d.SkipValue() != nil {
				return errNotJSON
			}
			if i := slices.Index(s.required, name); i >= 0 {
				seen[i] = true
			}
		}
		var missing []string
		for i, ok := range seen {
			if child, _ := s.member([]byte(s.required[i])); !ok && (child == nil || !child.nullType) {
				missing = append(missing, s.required[i])
			}
		}
		if len(missing) > 0 {
			return fmt.Errorf("%s: missing required member(s) %s", p, strings.Join(missing, ", "))
		}
	}
	d := jsontext.NewDecoder(bytes.NewReader(v))
	d.ReadToken()
	for d.PeekKind() != '}' {
		tok, err := d.ReadToken()
		if err != nil {
			return errNotJSON
		}
		name := tok.String()
		child, ok := s.member([]byte(name))
		if !ok {
			return fmt.Errorf("%s: unknown member %q", p, name)
		}
		val, err := d.ReadValue()
		if err != nil {
			return errNotJSON
		}
		*p = append(*p, name)
		err = child.walk(val, p)
		*p = (*p)[:len(*p)-1]
		if err != nil {
			return err
		}
	}
	return nil
}

var errNotJSON = errors.New("reply is not one valid JSON value")
