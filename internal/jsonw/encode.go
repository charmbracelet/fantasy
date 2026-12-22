package jsonw

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"io"
	"maps"
	"math"
	"slices"
	"strconv"
	"unicode/utf8"
)

// The errors an Enc can report.
var (
	ErrBadFloat = errors.New("fantasy: NaN or infinite number")
	ErrBadRaw   = errors.New("fantasy: invalid raw JSON value")
)

// Enc appends JSON to B and keeps the first error, so encoders read
// linearly. Its output is canonical jsontext: compact, strings quoted as
// jsontext.AppendQuote does, so a jsontext.Encoder with default options
// passes it through unchanged (see WriteTo).
type Enc struct {
	B   []byte
	Err error

	dec     *jsontext.Decoder // for Raw, made on first use
	src     bytes.Buffer
	scratch []byte
}

// Fail records err unless an earlier error was recorded.
func (e *Enc) Fail(err error) {
	if e.Err == nil {
		e.Err = err
	}
}

// Str appends s quoted.
func (e *Enc) Str(s string) { e.B = AppendQuote(e.B, s) }

// Raw appends a caller-supplied value (schemas, tool input, Extra),
// compacted with its strings canonicalized: the same bytes
// jsontext.Value.Compact(PreserveRawStrings(false)) gives, so the body is
// identical whether it comes from Encode or json.Marshal, and invalid
// UTF-8 becomes U+FFFD as everywhere else. Duplicate names are allowed.
// It walks tokens with a jsontext.Decoder rather than calling Compact,
// which would link jsontext's encoder (~50 KiB).
func (e *Enc) Raw(v jsontext.Value) {
	start := len(e.B)
	if err := e.compact(v); err != nil {
		e.B = e.B[:start]
		e.Fail(ErrBadRaw)
	}
}

func (e *Enc) compact(v []byte) error {
	if e.dec == nil {
		e.dec = new(jsontext.Decoder)
	}
	d := e.dec
	e.src = *bytes.NewBuffer(v) // aliased, not copied
	d.Reset(&e.src, jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	done := false
	for {
		k := d.PeekKind()
		if k == 0 { // end of input or a syntax error
			if _, err := d.ReadToken(); err != io.EOF || !done {
				return ErrBadRaw
			}
			return nil
		}
		if done {
			return ErrBadRaw // a second top-level value
		}
		if depth := d.StackDepth(); depth > 0 && k != '}' && k != ']' {
			switch kind, n := d.StackIndex(depth); {
			case kind == '{' && n%2 == 1:
				e.B = append(e.B, ':')
			case n > 0:
				e.B = append(e.B, ',')
			}
		}
		switch k {
		case '{', '[', '}', ']':
			if _, err := d.ReadToken(); err != nil {
				return err
			}
			e.B = append(e.B, byte(k))
		default:
			lit, err := d.ReadValue()
			if err != nil {
				return err
			}
			if k == '"' {
				e.rawString(lit)
			} else {
				e.B = append(e.B, lit...) // numbers keep their spelling, as Compact does
			}
		}
		done = d.StackDepth() == 0
	}
}

// rawString appends a quoted string from the input in canonical form. A
// string without escapes and with valid UTF-8 already is canonical.
func (e *Enc) rawString(q []byte) {
	if bytes.IndexByte(q, '\\') < 0 && utf8.Valid(q) {
		e.B = append(e.B, q...)
		return
	}
	e.scratch, _ = jsontext.AppendUnquote(e.scratch[:0], q) // bad UTF-8 and surrogates become U+FFFD
	e.B = AppendQuote(e.B, string(e.scratch))
}

// List writes n elements with f between brackets.
func (e *Enc) List(n int, f func(i int)) {
	e.B = append(e.B, '[')
	for i := range n {
		if i > 0 {
			e.B = append(e.B, ',')
		}
		f(i)
	}
	e.B = append(e.B, ']')
}

// Object opens an object whose members extra may replace. A key in extra
// with a nil or empty value deletes that member instead, modeled ones
// included; a JSON null is sent as null.
func (e *Enc) Object(extra map[string]jsontext.Value) Obj {
	e.B = append(e.B, '{')
	return Obj{e: e, extra: extra}
}

// Obj writes one object's members, adding commas and skipping members
// that extra replaces or deletes.
type Obj struct {
	e     *Enc
	extra map[string]jsontext.Value
	n     int
}

// Name writes a member name unless extra replaces or deletes it, and
// reports whether the caller should write the value.
func (o *Obj) Name(k string) bool {
	if len(o.extra) > 0 {
		if _, ok := o.extra[k]; ok {
			return false
		}
	}
	o.Key(k)
	return true
}

// Key writes a member name unconditionally.
func (o *Obj) Key(k string) {
	if o.n > 0 {
		o.e.B = append(o.e.B, ',')
	}
	o.n++
	o.e.B = AppendQuote(o.e.B, k)
	o.e.B = append(o.e.B, ':')
}

// Str writes a non-empty string member.
func (o *Obj) Str(k, v string) {
	if v != "" {
		o.StrAlways(k, v)
	}
}

// StrAlways writes a string member, even an empty one.
func (o *Obj) StrAlways(k, v string) {
	if o.Name(k) {
		o.e.Str(v)
	}
}

// Int writes an integer member, even a zero one.
func (o *Obj) Int(k string, v int64) {
	if o.Name(k) {
		o.e.B = strconv.AppendInt(o.e.B, v, 10)
	}
}

// OptInt writes a non-zero integer member.
func (o *Obj) OptInt(k string, v int64) {
	if v != 0 {
		o.Int(k, v)
	}
}

// Float writes a number member unless v is nil. NaN and infinity fail e.
func (o *Obj) Float(k string, v *float64) {
	if v == nil || !o.Name(k) {
		return
	}
	if math.IsNaN(*v) || math.IsInf(*v, 0) {
		o.e.Fail(ErrBadFloat)
		return
	}
	o.e.B = jsontext.AppendFloat(o.e.B, *v, 64)
}

// Bool writes a boolean member unless v is nil.
func (o *Obj) Bool(k string, v *bool) {
	if v != nil && o.Name(k) {
		o.e.B = strconv.AppendBool(o.e.B, *v)
	}
}

// Flag writes true, and nothing for false.
func (o *Obj) Flag(k string, v bool) {
	if v && o.Name(k) {
		o.e.B = append(o.e.B, "true"...)
	}
}

// Raw writes a non-empty raw member.
func (o *Obj) Raw(k string, v jsontext.Value) {
	if len(v) > 0 && o.Name(k) {
		o.e.Raw(v)
	}
}

// RawOr writes v, or def when v is empty.
func (o *Obj) RawOr(k string, v jsontext.Value, def string) {
	if !o.Name(k) {
		return
	}
	if len(v) == 0 {
		v = jsontext.Value(def)
	}
	o.e.Raw(v)
}

// End writes extra in sorted order, so bodies are byte-stable for prompt
// caching, then closes the object. Empty extra values write nothing: they
// only delete.
func (o *Obj) End() {
	if len(o.extra) > 0 {
		for _, k := range slices.Sorted(maps.Keys(o.extra)) {
			if v := o.extra[k]; len(v) > 0 {
				o.Key(k)
				o.e.Raw(v)
			}
		}
	}
	o.e.B = append(o.e.B, '}')
}

// WriteTo hands e's bytes to je, for MarshalJSONTo. They are already
// canonical, so with default options je copies them unchanged and
// json.Marshal equals the package's Encode; options the caller chose
// (indentation, rejecting duplicate names in raw values) still apply.
func WriteTo(je *jsontext.Encoder, e *Enc) error {
	if e.Err != nil {
		return e.Err
	}
	return je.WriteValue(e.B)
}
