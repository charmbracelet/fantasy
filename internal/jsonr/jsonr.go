// Package jsonr is the decoder kit shared by the api packages' hand-written
// response decoders: token walkers over jsontext.Decoder that never import
// encoding/json/v2. Errors carry the caller's API name as a prefix.
package jsonr

import (
	"bytes"
	"encoding/json/jsontext"
	"fmt"
)

// Str reads a string (or null) and returns its unescaped bytes. They alias
// the decoder or scratch and are valid only until the next read.
func Str(d *jsontext.Decoder, scratch *[]byte, api string) ([]byte, error) {
	v, err := d.ReadValue()
	if err != nil {
		return nil, err
	}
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
	if *m == nil {
		*m = make(map[string]jsontext.Value)
	}
	(*m)[key] = bytes.Clone(v)
	return nil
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
