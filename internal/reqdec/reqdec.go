// Package reqdec is the request-decoder kit shared by the api packages'
// server-direction decoders: a jsontext.Decoder over the client's body
// that names the member being read, keeps the first failure, and refuses
// what fantasy cannot carry back. It is server-only; client code must not
// import it, so a client binary never links a request decoder.
package reqdec

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"io"
	"strconv"
	"strings"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonr"
)

// Names remembers the member names seen so far in one object. A request
// has fewer than eight members on the usual path, so a fixed array avoids
// a map allocation and only overflow falls back to one.
type Names struct {
	small [8]string
	n     int
	big   map[string]struct{}
}

// Seen records name and reports whether it was already there.
func (s *Names) Seen(name string) bool {
	if s.big != nil {
		if _, ok := s.big[name]; ok {
			return true
		}
		s.big[name] = struct{}{}
		return false
	}
	for _, v := range s.small[:s.n] {
		if v == name {
			return true
		}
	}
	if s.n < len(s.small) {
		s.small[s.n] = name
		s.n++
		return false
	}
	s.big = make(map[string]struct{}, 2*len(s.small))
	for _, v := range s.small {
		s.big[v] = struct{}{}
	}
	s.big[name] = struct{}{}
	return false
}

// MaxDepth bounds how deeply the objects of a request may nest. Every
// walk is recursive (With's callback may call With again), so a body of
// unbounded nesting is refused instead of growing the stack without limit.
// No real request nests anywhere near this.
const MaxDepth = 64

// Decoder reads a request body with one jsontext.Decoder; At names the
// member being read, for errors. The first failure is kept in Err, so a
// caller can read past the rest of an object without losing it.
type Decoder struct {
	D   *jsontext.Decoder
	S   []byte // scratch for unquoting strings
	At  string
	API string
	Err *fantasy.Error
	// Names holds the top-level member names read so far: a repeated name
	// is rejected rather than merged.
	Names Names
	// Src is what D reads: the body, or the raw value of the object a
	// With-callback walks. A Snippet of a refused block is cut from it.
	Src []byte
	// depth counts the With and List walks in progress, bounded by MaxDepth.
	depth int
}

// Open starts reading body, with api naming errors. It reports whether the
// body is a JSON object, the only shape a request has.
func (d *Decoder) Open(body []byte, api string) bool {
	d.API, d.Src = api, body
	d.D = jsontext.NewDecoder(bytes.NewReader(body), jsontext.AllowDuplicateNames(true))
	return d.D.PeekKind() == '{'
}

// End refuses anything after the request object: a second object would be
// a second request, and a client that reads one only would lose it.
func (d *Decoder) End() {
	if d.Err != nil {
		return
	}
	if _, err := d.D.ReadToken(); !errors.Is(err, io.EOF) {
		d.Fail("", "invalid JSON: trailing data after the request object")
	}
}

// Fail records the first failure, naming the member it belongs to.
func (d *Decoder) Fail(param, msg string) {
	if d.Err == nil {
		d.Err = &fantasy.Error{Kind: fantasy.ErrInvalidRequest, API: d.API, Param: param, Message: msg}
	}
}

// ReadErr maps a failed read of the member At to the request error.
func (d *Decoder) ReadErr(err error) {
	if err == nil || d.Err != nil {
		return
	}
	msg := WireMessage(err, d.API)
	if d.At == "" {
		msg = "invalid JSON: " + msg
	}
	d.Fail(d.At, msg)
}

// WireMessage is err without the package prefixes the wire decoder adds.
func WireMessage(err error, api string) string {
	return strings.TrimPrefix(strings.TrimPrefix(err.Error(), api+": "), "jsontext: ")
}

// RepeatedName is the error for a member name that appears twice: merging
// would keep both values of a list member or silently keep the last of a
// scalar one.
func (d *Decoder) RepeatedName(param, name string) *fantasy.Error {
	return &fantasy.Error{Kind: fantasy.ErrInvalidRequest, API: d.API, Param: param, Message: "member " + name + " appears twice"}
}

// Str reads a string member; null reads as absent and any other type fails.
func (d *Decoder) Str() string {
	switch d.D.PeekKind() {
	case 'n':
		d.ReadErr(d.D.SkipValue())
		return ""
	case '"':
	}
	s, err := jsonr.String(d.D, &d.S, d.API)
	d.ReadErr(err)
	return s
}

// StrRequired is Str for a member that null cannot unset.
func (d *Decoder) StrRequired() string {
	if d.D.PeekKind() != '"' {
		d.Fail(d.At, d.At+" must be a string")
		d.Skip()
		return ""
	}
	s, err := jsonr.String(d.D, &d.S, d.API)
	d.ReadErr(err)
	return s
}

// Raw reads any member as a copy that outlives the next read.
func (d *Decoder) Raw() jsontext.Value {
	v, err := jsonr.Raw(d.D)
	d.ReadErr(err)
	return v
}

// Int reads an integer member, accepting a number written as a float when
// its value is exactly an integer (jsonr.Int); null is 0.
func (d *Decoder) Int() (int64, bool) {
	v, err := jsonr.Int(d.D, d.API)
	d.ReadErr(err)
	return v, err == nil
}

// Skip steps over the value of a failed or unwanted member.
func (d *Decoder) Skip() {
	if d.D.PeekKind() != 0 {
		d.ReadErr(d.D.SkipValue())
	}
}

// Number reads a number or null. integral rejects a fraction or exponent.
func (d *Decoder) Number(where string, integral bool) *float64 {
	t, err := d.D.ReadToken()
	d.ReadErr(err)
	if err != nil || t.Kind() == 'n' {
		return nil
	}
	if t.Kind() != '0' || integral && strings.ContainsAny(t.String(), ".eE") {
		d.Fail(where, where+" must be a number or null")
		return nil
	}
	f, err := t.Float()
	if err != nil {
		d.Fail(where, where+" must be a number or null")
		return nil
	}
	return &f
}

// Integer reads an integer or null; a fraction is not one.
func (d *Decoder) Integer(where string) *int64 {
	t, err := d.D.ReadToken()
	d.ReadErr(err)
	if err != nil || t.Kind() == 'n' {
		return nil
	}
	if t.Kind() != '0' {
		d.Fail(where, where+" must be an integer or null")
		return nil
	}
	n, err := t.Int()
	if err != nil {
		d.Fail(where, where+" must be an integer or null")
		return nil
	}
	return &n
}

// Boolean reads a boolean or null. Each read returns a fresh *bool, so a
// caller that keeps two cannot write one through the other (or race another
// goroutine's read).
func (d *Decoder) Boolean(where string) *bool {
	switch v := d.Raw(); v.Kind() {
	case 'n':
		return nil
	case 't':
		b := true
		return &b
	case 'f':
		b := false
		return &b
	}
	if d.Err == nil {
		d.Fail(where, where+" must be a boolean or null")
	}
	return nil
}

// Text is the string value v; any other value fails at where.
func (d *Decoder) Text(where string, v jsontext.Value) string {
	d.At = where
	if v.Kind() != '"' {
		d.Fail(where, where+" must be a string")
		return ""
	}
	b, err := jsontext.AppendUnquote(nil, v)
	d.ReadErr(err)
	return string(b)
}

// enter counts a walk into the value at where, which a walk's end undoes; it
// fails a value nested deeper than MaxDepth.
func (d *Decoder) enter(where string) bool {
	if d.depth >= MaxDepth {
		d.Fail(where, where+" is nested too deeply")
		return false
	}
	d.depth++
	return true
}

// List calls f with each element of the array v, named by its index. f
// reads the element's own members with With; the walk stops at the first
// failure.
func (d *Decoder) List(where string, v jsontext.Value, f func(where string, v jsontext.Value)) {
	d.At = where
	if v.Kind() != '[' {
		d.Fail(where, where+" must be an array")
		return
	}
	if !d.enter(where) {
		return
	}
	outer := d.D
	d.D = subDecoder(v)
	d.D.ReadToken() // the array's bracket
	for i := 0; d.D.PeekKind() != ']'; i++ {
		e, err := jsonr.Raw(d.D)
		if err != nil {
			d.ReadErr(err)
			break
		}
		f(where+"["+strconv.Itoa(i)+"]", e)
		if d.Err != nil {
			break
		}
	}
	d.D, d.At = outer, where
	d.depth--
}

// ErrStop stops a With walk at its first failure; With reports it through
// Err instead.
var ErrStop = errors.New("reqdec: stop reading this object")

// With hands each member of the object v to f, which reads the value from
// d.D. rejectRepeats refuses a member name that appears twice: a map or a
// scalar field the callback fills would silently keep only the last. The
// walk stops at the first failure.
func (d *Decoder) With(where string, v jsontext.Value, f func(name string), rejectRepeats bool) {
	d.At = where
	if v.Kind() != '{' {
		d.Fail(where, where+" must be an object")
		return
	}
	if !d.enter(where) {
		return
	}
	outer, src := d.D, d.Src
	d.D, d.Src = subDecoder(v), v
	var names Names
	err := jsonr.Object(d.D, &d.S, d.API, func(name []byte) error {
		key := string(name) // name is invalid after the next read
		d.At = where + "." + key
		if rejectRepeats && names.Seen(key) {
			d.Err = d.RepeatedName(d.At, key)
			return ErrStop
		}
		f(key)
		if d.Err != nil {
			return ErrStop
		}
		return nil
	})
	d.D, d.Src, d.At = outer, src, where
	d.depth--
	if !errors.Is(err, ErrStop) {
		d.ReadErr(err)
	}
}

// Extra keeps a member fantasy does not model whole in *m, unless it
// repeats an object member name: downstream readers of that JSON would
// disagree about which value a key names, and one of them would be lost.
func (d *Decoder) Extra(key string, v jsontext.Value, m *map[string]jsontext.Value) {
	d.extra(key, key, v, m)
}

// extra is Extra with the parameter an error names, for a member of a walk.
func (d *Decoder) extra(param, key string, v jsontext.Value, m *map[string]jsontext.Value) {
	if d.Err != nil {
		return
	}
	if jsonr.HasDuplicateNames(v) {
		d.Fail(param, "a value repeats an object member name, which cannot be passed through")
		return
	}
	jsonr.ExtraValueKey(m, key, v)
}

// ExtraMember is Extra for the value of member name, still to be read. It
// is called from a walk that names the member in At (tools[0].x); at the
// top level At is the name alone. Either way the error names it there.
func (d *Decoder) ExtraMember(name []byte, m *map[string]jsontext.Value) {
	key := string(name) // name is invalid after the next read
	v, err := d.D.ReadValue()
	if err != nil {
		d.ReadErr(err)
		return
	}
	param := key
	if d.At == key || strings.HasSuffix(d.At, "."+key) {
		param = d.At
	}
	d.extra(param, key, v, m)
}

// Snippet is the beginning of what D read from offset start, cut short.
func (d *Decoder) Snippet(start int64) string {
	end := min(d.D.InputOffset(), int64(len(d.Src)))
	if start < 0 || start >= end {
		return "…"
	}
	s := bytes.TrimLeft(d.Src[start:min(end, start+snippetLen)], ", \t\r\n")
	if end-start > snippetLen {
		return string(s) + "…"
	}
	return string(s)
}

// snippetLen is the most bytes of a refused block an error quotes.
const snippetLen = 60

// Unquote is the string value v, "" for any other value.
func Unquote(v jsontext.Value) string {
	if v.Kind() != '"' {
		return ""
	}
	b, _ := jsontext.AppendUnquote(nil, v)
	return string(b)
}

// Sub is a decoder over one raw value, for a caller that walks it without
// the member naming With and List do.
func Sub(v jsontext.Value) *jsontext.Decoder {
	return jsontext.NewDecoder(bytes.NewReader(v), jsontext.AllowDuplicateNames(true))
}

func subDecoder(v jsontext.Value) *jsontext.Decoder { return Sub(v) }

// ParseEffort maps a reasoning effort name the OpenAI APIs spell to a
// fantasy.Effort. ok is false for a name none of them names, which a caller
// keeps raw rather than dropping.
func ParseEffort(s string) (fantasy.Effort, bool) {
	switch s {
	case "none":
		return fantasy.EffortNone, true
	case "minimal":
		return fantasy.EffortMinimal, true
	case "low":
		return fantasy.EffortLow, true
	case "medium":
		return fantasy.EffortMedium, true
	case "high":
		return fantasy.EffortHigh, true
	case "xhigh":
		return fantasy.EffortXHigh, true
	}
	return fantasy.EffortDefault, false
}

// StrictState tracks the function tools' strict declarations. The wire has
// one switch per tool but Options.StrictTools has one per request, so a
// disagreement means the tools list has to travel raw.
type StrictState struct {
	Seen  bool
	State byte
	Mixed bool
}

// The strict declaration of one tool.
const (
	StrictAbsent byte = iota
	StrictNull
	StrictFalse
	StrictTrue
)

// StrictOf is the state of a raw strict value; ok is false for a value that
// is neither a boolean nor null.
func StrictOf(v jsontext.Value) (state byte, ok bool) {
	switch v.Kind() {
	case 0:
		return StrictAbsent, true
	case 'n':
		return StrictNull, true
	case 't':
		return StrictTrue, true
	case 'f':
		return StrictFalse, true
	}
	return StrictAbsent, false
}

// Observe records one tool's declaration.
func (s *StrictState) Observe(state byte) {
	if s.Seen && s.State != state {
		s.Mixed = true
	}
	s.Seen, s.State = true, state
}

// Uniform is the one declaration every tool agreed on; ok is false when
// none was given, they disagreed, or the agreement was null or absent.
func (s *StrictState) Uniform() (*bool, bool) {
	if s.Mixed {
		return nil, false
	}
	return s.Last()
}

// Last is the last declaration seen, for a caller that keeps the tools raw
// when they disagreed but still reports a switch for introspection.
func (s *StrictState) Last() (*bool, bool) {
	switch {
	case s.Seen && s.State == StrictTrue:
		b := true
		return &b, true
	case s.Seen && s.State == StrictFalse:
		b := false
		return &b, true
	}
	return nil, false
}

// RawOK reports whether a raw value the decoder keeps whole can be passed
// through: one that repeats an object member name cannot (see Extra).
func (d *Decoder) RawOK(where string, v jsontext.Value) bool {
	if jsonr.HasDuplicateNames(v) {
		d.Fail(where, "a value repeats an object member name, which cannot be passed through")
		return false
	}
	return true
}
