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

// Int reads an integer (or null as 0).
func Int(d *jsontext.Decoder, api string) (int64, error) {
	t, err := d.ReadToken()
	if err != nil {
		return 0, err
	}
	switch t.Kind() {
	case '0':
		return t.Int()
	case 'n':
		return 0, nil
	}
	return 0, fmt.Errorf("%s: expected number, got %s", api, t.Kind())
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
