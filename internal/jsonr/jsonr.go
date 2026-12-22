// Package jsonr is the decoder kit shared by the api packages' hand-written
// response decoders: token walkers over jsontext.Decoder that never import
// encoding/json/v2. Errors carry the caller's API name as a prefix.
package jsonr

import (
	"bytes"
	"encoding/json/jsontext"
	"fmt"
	"io"
)

// Str reads a string (or null) and returns its unescaped bytes. They alias
// the decoder or scratch and are valid only until the next read.
func Str(d *jsontext.Decoder, scratch *[]byte, api string) ([]byte, error) {
	v, err := d.ReadValue()
	if err != nil {
		return nil, err
	}
	return StrValue(v, scratch, api)
}

// StrValue is Str for a value already read. The returned bytes alias v or
// scratch.
func StrValue(v jsontext.Value, scratch *[]byte, api string) ([]byte, error) {
	switch v.Kind() {
	case '"':
	case 'n':
		return nil, nil
	default:
		return nil, fmt.Errorf("%s: expected string, got %s", api, v.Kind())
	}
	if bytes.IndexByte(v, '\\') < 0 {
		return v[1 : len(v)-1], nil
	}
	var err error
	*scratch, err = jsontext.AppendUnquote((*scratch)[:0], v)
	return *scratch, err
}

// String reads a string (or null) as a Go string.
func String(d *jsontext.Decoder, scratch *[]byte, api string) (string, error) {
	b, err := Str(d, scratch, api)
	if len(b) == 0 {
		return "", err
	}
	return string(b), err
}

// Name reads a string, returning the matching element of names instead of
// allocating; hot names first, since a scan is smaller than a switch and
// as fast.
func Name(d *jsontext.Decoder, scratch *[]byte, api string, names []string) (string, error) {
	b, err := Str(d, scratch, api)
	if err != nil || len(b) == 0 {
		return "", err
	}
	for _, n := range names {
		if string(b) == n {
			return n, nil
		}
	}
	return string(b), nil
}

// Int reads an integer (or null as 0). A number written as a float is
// accepted when it is exactly an integer (10.0, 1e3), since OpenAI- and
// Anthropic-compatible proxies send token counts that way; 1.5, a number
// beyond int64 and a string are errors.
func Int(d *jsontext.Decoder, api string) (int64, error) {
	t, err := d.ReadToken()
	if err != nil {
		return 0, err
	}
	switch t.Kind() {
	case '0':
		if n, err := t.Int(); err == nil {
			return n, nil
		}
		n, ok := integral(t.String())
		if !ok {
			return 0, fmt.Errorf("%s: expected integer, got %s", api, t.String())
		}
		return n, nil
	case 'n':
		return 0, nil
	}
	return 0, fmt.Errorf("%s: expected number, got %s", api, t.Kind())
}

// integral reads the JSON number s as an int64 when its exact decimal value
// is an integer in range. It works on the digits rather than a float64,
// which would round counts above 2^53, and by hand rather than with
// strings and strconv, which would link their Unicode tables into every
// client.
func integral(s string) (int64, bool) {
	neg := len(s) > 0 && s[0] == '-'
	if neg {
		s = s[1:]
	}
	var val uint64 // significant digits, trailing zeros held back in zeros
	var zeros, frac int64
	inFrac := false
	i := 0
	for ; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '.':
			inFrac = true
			continue
		case c < '0' || c > '9':
			goto exponent
		}
		if inFrac {
			frac++
		}
		if c == '0' {
			if val != 0 {
				zeros++
			}
			continue
		}
		for ; zeros > 0; zeros-- {
			if val > ^uint64(0)/10 {
				return 0, false
			}
			val *= 10
		}
		if val > (^uint64(0)-uint64(c-'0'))/10 {
			return 0, false
		}
		val = val*10 + uint64(c-'0')
	}
exponent:
	var exp int64
	if i < len(s) { // e or E, an optional sign, digits
		i++
		eneg := i < len(s) && s[i] == '-'
		if i < len(s) && (s[i] == '-' || s[i] == '+') {
			i++
		}
		for ; i < len(s); i++ {
			if exp < 1<<40 { // saturate: no such exponent lands in int64
				exp = exp*10 + int64(s[i]-'0')
			}
		}
		if eneg {
			exp = -exp
		}
	}
	if val == 0 {
		return 0, true // 0, 0.0, -0, 0e5
	}
	// The value is val * 10^e. Zeros held back and the fraction's digits
	// both move the decimal point.
	e := exp - frac + zeros
	if e < 0 {
		return 0, false
	}
	for ; e > 0; e-- {
		if val > ^uint64(0)/10 {
			return 0, false
		}
		val *= 10
	}
	if neg {
		return -int64(val), val <= 1<<63 // val == 1<<63 wraps to math.MinInt64
	}
	return int64(val), val < 1<<63
}

// Raw returns a copy of the next value; null stays a literal null, as
// reflective decoding into a jsontext.Value keeps it.
func Raw(d *jsontext.Decoder) (jsontext.Value, error) {
	v, err := d.ReadValue()
	if err != nil {
		return nil, err
	}
	return bytes.Clone(v), nil
}

// RawArray returns a copy of each element of the JSON array v, in order.
// A value that is not an array yields nil; an array that stops parsing
// yields the elements read so far.
func RawArray(v jsontext.Value) []jsontext.Value {
	if v.Kind() != '[' {
		return nil
	}
	d := jsontext.NewDecoder(bytes.NewReader(v), jsontext.AllowDuplicateNames(true))
	if t, err := d.ReadToken(); err != nil || t.Kind() != '[' {
		return nil
	}
	var out []jsontext.Value
	for d.PeekKind() != ']' {
		e, err := Raw(d)
		if err != nil {
			return out
		}
		out = append(out, e)
	}
	return out
}

// Bool reads a boolean, with null as false. Anything else is an error
// naming api.
func Bool(d *jsontext.Decoder, api string) (bool, error) {
	t, err := d.ReadToken()
	if err != nil {
		return false, err
	}
	switch t.Kind() {
	case 't', 'f':
		return t.Bool(), nil
	case 'n':
		return false, nil
	}
	return false, fmt.Errorf("%s: expected boolean, got %s", api, t.Kind())
}

// AppendGrow appends s to b, growing b by doubling (as strings.Builder
// does) so accumulated stream text does not recopy at every 1.25x step.
// It is behaviourally the same as append(b, s...).
func AppendGrow(b []byte, s string) []byte {
	if len(s) <= cap(b)-len(b) {
		return append(b, s...)
	}
	n := 2*cap(b) + len(s)
	if n < len(b)+len(s) {
		n = len(b) + len(s)
	}
	nb := make([]byte, len(b), n)
	copy(nb, b)
	return append(nb, s...)
}

// Extra stores a copy of the value of member name in *m.
func Extra(d *jsontext.Decoder, m *map[string]jsontext.Value, name []byte) error {
	key := string(name) // name is invalid after the next read
	v, err := d.ReadValue()
	if err != nil {
		return err
	}
	ExtraValueKey(m, key, v)
	return nil
}

// ExtraValueKey stores a copy of v under key in *m, however large.
func ExtraValueKey(m *map[string]jsontext.Value, key string, v jsontext.Value) {
	put(m, key, v, false, false)
}

// put is the one setter behind the Extra and InfoExtra families: bounded
// skips null, empty and over-limit values (ResponseInfo.Extra and the
// per-decoder capture that feeds it); keep leaves *m alone when it already
// holds the same bytes, so a decoder reused across stream chunks costs no
// allocation for an unchanged repeated member.
func put(m *map[string]jsontext.Value, key string, v jsontext.Value, bounded, keep bool) {
	if bounded && !infoOK(v) {
		return
	}
	if keep && *m != nil {
		if prev, ok := (*m)[key]; ok && bytes.Equal(prev, v) {
			return
		}
	}
	if *m == nil {
		*m = make(map[string]jsontext.Value)
	}
	(*m)[key] = bytes.Clone(v)
}

// MaxResponseExtra is the largest raw JSON value ResponseInfo.Extra keeps;
// a top-level response member bigger than this is skipped. It is also the
// boundary response decoders use for their own bounded info capture.
const MaxResponseExtra = 4096

// infoOK reports whether v is a response member worth keeping: not null,
// not empty, and at most MaxResponseExtra raw bytes.
func infoOK(v jsontext.Value) bool {
	return len(v) > 0 && len(v) <= MaxResponseExtra && v.Kind() != 'n'
}

// InfoExtra stores a bounded copy of v under name in *m, skipping null,
// empty and over-limit values. It is for ResponseInfo.Extra and the
// per-decoder capture that feeds it.
func InfoExtra(m *map[string]jsontext.Value, name []byte, v jsontext.Value) {
	put(m, string(name), v, true, false)
}

// InfoExtraKey is InfoExtra for a key already copied.
func InfoExtraKey(m *map[string]jsontext.Value, key string, v jsontext.Value) {
	put(m, key, v, true, false)
}

// KeepInfoExtra is InfoExtra that leaves *m alone when it already holds the
// same bytes under name, so a decoder reused across stream chunks costs no
// allocation for an unchanged repeated member. The map lookup converts name
// without copying it; only a changed value pays for the key.
func KeepInfoExtra(m *map[string]jsontext.Value, name []byte, v jsontext.Value) {
	if !infoOK(v) {
		return
	}
	if *m != nil {
		if prev, ok := (*m)[string(name)]; ok && bytes.Equal(prev, v) {
			return
		}
	}
	put(m, string(name), v, false, false)
}

// KeepInfoExtraKey is KeepInfoExtra for a key already copied.
func KeepInfoExtraKey(m *map[string]jsontext.Value, key string, v jsontext.Value) {
	put(m, key, v, true, true)
}

// MergeInfo merges the bounded entries of src into *dst. With overwrite
// false, an existing key in *dst wins. Equal values are not re-copied.
func MergeInfo(dst *map[string]jsontext.Value, src map[string]jsontext.Value, overwrite bool) {
	for k, v := range src {
		if !infoOK(v) {
			continue
		}
		if !overwrite {
			if _, ok := (*dst)[k]; ok {
				continue
			}
		}
		if *dst != nil {
			if prev, ok := (*dst)[k]; ok && bytes.Equal(prev, v) {
				continue
			}
		}
		if *dst == nil {
			*dst = make(map[string]jsontext.Value, len(src))
		}
		(*dst)[k] = bytes.Clone(v)
	}
}

// CloneInfo returns a deep copy of m: every value's bytes are copied too.
func CloneInfo(m map[string]jsontext.Value) map[string]jsontext.Value {
	if m == nil {
		return nil
	}
	c := make(map[string]jsontext.Value, len(m))
	for k, v := range m {
		c[k] = bytes.Clone(v)
	}
	return c
}

// Object walks the members of the next object (null is empty), calling f
// with each name; f must consume the value. name is valid only until f's
// first read.
func Object(d *jsontext.Decoder, scratch *[]byte, api string, f func(name []byte) error) error {
	t, err := d.ReadToken()
	if err != nil {
		return err
	}
	switch t.Kind() {
	case '{':
	case 'n':
		return nil
	default:
		return fmt.Errorf("%s: expected object, got %s", api, t.Kind())
	}
	for d.PeekKind() != '}' {
		name, err := Str(d, scratch, api)
		if err != nil {
			return err
		}
		if err := f(name); err != nil {
			return err
		}
	}
	_, err = d.ReadToken()
	return err
}

// HasDuplicateNames reports whether v holds an object that repeats a
// member name, at any depth. The encoders refuse to write such a value, so
// a decoder that passes one through must reject it instead. A v that is not
// one whole JSON value, or nests deeper than jsontext reads, counts as
// repeating one: what cannot be checked must not pass. Invalid UTF-8 is
// fine, as it is to the encoders.
func HasDuplicateNames(v jsontext.Value) bool {
	d := jsontext.NewDecoder(bytes.NewReader(v), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	if dup, err := dupNames(d); dup || err != nil {
		return true
	}
	_, err := d.ReadToken()
	return err != io.EOF
}

// dupNames walks the next value. It stops at the first error: the decoder
// does not move past one, so reading on would never end.
func dupNames(d *jsontext.Decoder) (dup bool, err error) {
	var seen map[string]struct{}
	end := jsontext.Kind(']')
	switch d.PeekKind() {
	case '{':
		seen, end = map[string]struct{}{}, '}'
	case '[':
	default:
		return false, d.SkipValue()
	}
	if _, err := d.ReadToken(); err != nil {
		return false, err
	}
	for d.PeekKind() != end { // 0 on an error, which the next read returns
		if seen != nil {
			t, err := d.ReadToken()
			if err != nil {
				return false, err
			}
			name := t.String()
			if _, ok := seen[name]; ok {
				return true, nil
			}
			seen[name] = struct{}{}
		}
		if dup, err := dupNames(d); dup || err != nil {
			return dup, err
		}
	}
	_, err = d.ReadToken()
	return false, err
}
