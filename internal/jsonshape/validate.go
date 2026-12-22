package jsonshape

import (
	"bytes"
	"cmp"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Check validates v against the schema: every required member present at
// every level, a null only where the schema allows one, kinds that match,
// an integral number where the schema says integer, and no member a closed
// schema does not list. It reports the first problem, naming its path from
// rootLabel, the name of the root value in messages. It is for JSON that
// the caller has already checked is valid.
func (s *Shape) Check(v jsontext.Value, rootLabel string) error {
	c := checker{root: rootLabel}
	return s.walk(bytes.TrimSpace(v), &c)
}

// checker is the state of one Check: the labels from the root to the
// value being checked.
type checker struct {
	root  string
	path  []string
	depth int
	steps int
	// off is where the value being checked starts in the root value.
	off int
	// seen holds the outcome of every combinator schema at every value it
	// was checked against: alternatives of a recursive union revisit the
	// same pairs, exponentially often without it.
	seen map[visit]error
}

// visit is one schema checked against one value.
type visit struct {
	s   *Shape
	off int
}

func (c *checker) String() string {
	if len(c.path) == 0 {
		return c.root
	}
	var b strings.Builder
	for i, e := range c.path {
		if i > 0 && !strings.HasPrefix(e, "[") {
			b.WriteByte('.')
		}
		b.WriteString(e)
	}
	return b.String()
}

// at returns the full path of member name below the value being checked.
func (c *checker) at(name string) string { return c.String() + "." + name }

// maxCheckDepth bounds walk recursion. A value's nesting is already
// bounded by valid JSON; this stops a schema whose combinators refer back
// to themselves at the same value from recursing forever.
const maxCheckDepth = 256

// maxCheckSteps bounds the schema and value pairs one Check visits.
const maxCheckSteps = 1_000_000

// errCheckLimit ends the whole Check: running out of depth or steps says
// nothing about whether a value matches, so no anyOf may treat it as one
// alternative failing and go on to accept another.
var errCheckLimit = errors.New("schema is too recursive to check")

func (s *Shape) walk(v jsontext.Value, c *checker) error {
	if s == nil {
		return nil
	}
	if c.depth >= maxCheckDepth || c.steps >= maxCheckSteps {
		return errCheckLimit
	}
	c.depth++
	c.steps++
	defer func() { c.depth-- }()
	if len(s.anyOf) == 0 && len(s.allOf) == 0 {
		return s.check(v, c)
	}
	key := visit{s, c.off}
	if err, ok := c.seen[key]; ok {
		return err
	}
	err := s.check(v, c)
	if c.seen == nil {
		c.seen = map[visit]error{}
	}
	c.seen[key] = err
	return err
}

// check is walk for one schema and value not yet visited.
func (s *Shape) check(v jsontext.Value, c *checker) error {
	if s.Never {
		return fmt.Errorf("%s: the schema allows no value here", c)
	}
	k := KindOf(v[0])
	if k == KindNull {
		if !s.Nullable {
			return fmt.Errorf("%s must not be null", c)
		}
		return nil
	}
	if !s.Kinds.Accepts(k) {
		return fmt.Errorf("%s: expected %s, got %s", c, s.Kinds, k)
	}
	if k == KindNumber && s.Kinds != 0 && s.Kinds&KindNumber == 0 && !ValidIntegral(v) {
		return fmt.Errorf("%s: expected integer, got %s", c, v)
	}
	if len(s.anyOf) > 0 {
		var first error
		ok := false
		for _, alt := range s.anyOf {
			if alt.Kinds != 0 && !alt.Kinds.Accepts(k) {
				continue
			}
			err := alt.walk(v, c)
			if err == nil {
				ok = true
				break
			}
			if err == errCheckLimit {
				return err
			}
			if first == nil {
				first = err
			}
		}
		if !ok {
			if first == nil {
				first = fmt.Errorf("%s does not match any allowed form", c)
			}
			return first
		}
	}
	for _, alt := range s.allOf {
		if err := alt.walk(v, c); err != nil {
			return err
		}
	}
	switch k {
	case KindObject:
		return s.walkObject(v, c)
	case KindArray:
		if s.items == nil || s.tuple {
			return nil
		}
		d := jsontext.NewDecoder(bytes.NewReader(v))
		_, _ = d.ReadToken()
		base := c.off
		defer func() { c.off = base }()
		for i := 0; d.PeekKind() != ']'; i++ {
			e, err := d.ReadValue()
			if err != nil {
				return errNotJSON
			}
			c.path = append(c.path, fmt.Sprintf("[%d]", i))
			c.off = base + int(d.InputOffset()) - len(e)
			err = s.items.walk(e, c)
			c.path = c.path[:len(c.path)-1]
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Shape) walkObject(v jsontext.Value, c *checker) error {
	if len(s.required) > 0 {
		seen := make([]bool, len(s.required))
		d := jsontext.NewDecoder(bytes.NewReader(v))
		_, _ = d.ReadToken()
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
			if child, _ := s.Member([]byte(s.required[i])); !ok && (child == nil || !child.nullType) {
				name := cmp.Or(s.required[i], `""`)
				if len(c.path) > 0 {
					// Below the root the bare name does not say where it is.
					name += " (" + c.at(name) + ")"
				}
				missing = append(missing, name)
			}
		}
		if len(missing) > 0 {
			return fmt.Errorf("%s: missing required member(s) %s", c, strings.Join(missing, ", "))
		}
	}
	d := jsontext.NewDecoder(bytes.NewReader(v))
	_, _ = d.ReadToken()
	base := c.off
	defer func() { c.off = base }()
	for d.PeekKind() != '}' {
		tok, err := d.ReadToken()
		if err != nil {
			return errNotJSON
		}
		name := tok.String()
		child, ok := s.Member([]byte(name))
		if !ok {
			return fmt.Errorf("%s: unknown member %q", c, name)
		}
		val, err := d.ReadValue()
		if err != nil {
			return errNotJSON
		}
		c.path = append(c.path, cmp.Or(name, `""`))
		c.off = base + int(d.InputOffset()) - len(val)
		err = child.walk(val, c)
		c.path = c.path[:len(c.path)-1]
		if err != nil {
			return err
		}
	}
	return nil
}

var errNotJSON = errors.New("not one valid JSON value")
