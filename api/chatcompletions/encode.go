package chatcompletions

import (
	"encoding/json/jsontext"
	"errors"
	"maps"
	"math"
	"math/bits"
	"slices"
	"strconv"
	"sync"
	"unicode/utf8"
)

// The request encoder appends straight to a byte slice. Tool results make
// bodies megabytes of string data, and jsontext.Encoder spent 90% of its
// time quoting byte by byte; appendQuote copies clean runs 8 bytes at a
// time and produces exactly what jsontext.AppendQuote does.

var (
	errBadFloat = errors.New("chatcompletions: NaN or infinite number")
	errBadRaw   = errors.New("chatcompletions: invalid raw JSON value")
)

// encodePool recycles request buffers; a 1.8 MB body is otherwise
// reallocated on every agent step.
var encodePool sync.Pool

type encodeBuffer struct{ b []byte }

// Body is an encoded request. Release returns its memory for reuse; the
// bytes must not be touched afterwards.
type Body struct {
	b *encodeBuffer
}

// Bytes returns the encoded JSON.
func (b Body) Bytes() []byte {
	if b.b == nil {
		return nil
	}
	return b.b.b
}

// Release recycles the buffer. Calling it twice, or on a zero Body, is a no-op.
func (b *Body) Release() {
	if b.b == nil {
		return
	}
	if cap(b.b.b) <= 64<<20 {
		encodePool.Put(b.b)
	}
	b.b = nil
}

// Encode writes r into a pooled buffer in one pass.
func Encode(r *Request) (Body, error) {
	eb, _ := encodePool.Get().(*encodeBuffer)
	if eb == nil {
		eb = new(encodeBuffer)
	}
	e := enc{b: eb.b[:0]}
	e.request(r)
	eb.b = e.b
	if e.err != nil {
		encodePool.Put(eb)
		return Body{}, e.err
	}
	return Body{b: eb}, nil
}

// AppendRequest appends the JSON encoding of r to dst.
func AppendRequest(dst []byte, r *Request) ([]byte, error) {
	e := enc{b: dst}
	e.request(r)
	return e.b, e.err
}

// enc appends JSON and remembers the first error.
type enc struct {
	b   []byte
	err error
}

func (e *enc) fail(err error) {
	if e.err == nil {
		e.err = err
	}
}

// obj writes one object's members, adding commas and skipping members
// that extra replaces.
type obj struct {
	e     *enc
	extra map[string]jsontext.Value
	n     int
}

func (e *enc) object(extra map[string]jsontext.Value) obj {
	e.b = append(e.b, '{')
	return obj{e: e, extra: extra}
}

// name writes a member name unless extra replaces it.
func (o *obj) name(k string) bool {
	if len(o.extra) > 0 {
		if _, ok := o.extra[k]; ok {
			return false
		}
	}
	o.key(k)
	return true
}

func (o *obj) key(k string) {
	if o.n > 0 {
		o.e.b = append(o.e.b, ',')
	}
	o.n++
	o.e.b = appendQuote(o.e.b, k)
	o.e.b = append(o.e.b, ':')
}

func (o *obj) str(k, v string) {
	if v != "" {
		o.strAlways(k, v)
	}
}

func (o *obj) strAlways(k, v string) {
	if o.name(k) {
		o.e.b = appendQuote(o.e.b, v)
	}
}

func (o *obj) int(k string, v int64) {
	if v != 0 && o.name(k) {
		o.e.b = strconv.AppendInt(o.e.b, v, 10)
	}
}

func (o *obj) float(k string, v *float64) {
	if v == nil || !o.name(k) {
		return
	}
	if math.IsNaN(*v) || math.IsInf(*v, 0) {
		o.e.fail(errBadFloat)
		return
	}
	o.e.b = jsontext.AppendFloat(o.e.b, *v, 64)
}

func (o *obj) bool(k string, v *bool) {
	if v != nil && o.name(k) {
		o.e.b = strconv.AppendBool(o.e.b, *v)
	}
}

func (o *obj) flag(k string, v bool) {
	if v && o.name(k) {
		o.e.b = append(o.e.b, "true"...)
	}
}

func (o *obj) raw(k string, v jsontext.Value) {
	if len(v) > 0 && o.name(k) {
		o.e.raw(v)
	}
}

// end writes extra in sorted order, so bodies are byte-stable for prompt
// caching, then closes the object.
func (o *obj) end() {
	if len(o.extra) > 0 {
		for _, k := range slices.Sorted(maps.Keys(o.extra)) {
			o.key(k)
			o.e.raw(o.extra[k])
		}
	}
	o.e.b = append(o.e.b, '}')
}

// raw appends a caller-supplied value verbatim (schemas pass through
// untouched) once it is known to be valid JSON.
func (e *enc) raw(v jsontext.Value) {
	if !v.IsValid(jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true)) {
		e.fail(errBadRaw)
		return
	}
	e.b = append(e.b, v...)
}

// list writes n elements with f between brackets.
func (e *enc) list(n int, f func(i int)) {
	e.b = append(e.b, '[')
	for i := range n {
		if i > 0 {
			e.b = append(e.b, ',')
		}
		f(i)
	}
	e.b = append(e.b, ']')
}

func (e *enc) request(r *Request) {
	o := e.object(r.Extra)
	o.strAlways("model", r.Model)
	if o.name("messages") {
		e.list(len(r.Messages), func(i int) { e.message(&r.Messages[i]) })
	}
	if len(r.Tools) > 0 && o.name("tools") {
		e.list(len(r.Tools), func(i int) { e.tool(&r.Tools[i]) })
	}
	if !r.ToolChoice.IsZero() && o.name("tool_choice") {
		e.toolChoice(r.ToolChoice)
	}
	o.bool("parallel_tool_calls", r.ParallelToolCalls)
	o.int("max_tokens", int64(r.MaxTokens))
	o.int("max_completion_tokens", int64(r.MaxCompletionTokens))
	o.float("temperature", r.Temperature)
	o.float("top_p", r.TopP)
	o.float("frequency_penalty", r.FrequencyPenalty)
	o.float("presence_penalty", r.PresencePenalty)
	if r.Seed != nil && o.name("seed") {
		e.b = strconv.AppendInt(e.b, *r.Seed, 10)
	}
	o.int("n", int64(r.N))
	if len(r.Stop) > 0 && o.name("stop") {
		e.stop(r.Stop)
	}
	o.flag("stream", r.Stream)
	if s := r.StreamOptions; s != nil && o.name("stream_options") {
		so := e.object(s.Extra)
		so.flag("include_usage", s.IncludeUsage)
		so.end()
	}
	o.str("reasoning_effort", r.ReasoningEffort)
	if f := r.ResponseFormat; f != nil && o.name("response_format") {
		e.responseFormat(f)
	}
	o.str("user", r.User)
	o.end()
}

func (e *enc) message(m *Message) {
	o := e.object(m.Extra)
	o.str("role", m.Role)
	if !m.Content.IsZero() && o.name("content") {
		e.content(m.Content)
	}
	o.str("name", m.Name)
	o.str("reasoning_content", m.ReasoningContent)
	o.str("refusal", m.Refusal)
	if len(m.ToolCalls) > 0 && o.name("tool_calls") {
		e.list(len(m.ToolCalls), func(i int) { e.toolCall(&m.ToolCalls[i]) })
	}
	o.str("tool_call_id", m.ToolCallID)
	o.end()
}

func (e *enc) content(c Content) {
	if c.Parts == nil {
		e.b = appendQuote(e.b, c.Text)
		return
	}
	e.list(len(c.Parts), func(i int) { e.contentPart(&c.Parts[i]) })
}

func (e *enc) contentPart(p *ContentPart) {
	o := e.object(p.Extra)
	o.str("type", p.Type)
	switch p.Type {
	case PartText:
		o.strAlways("text", p.Text)
	case PartRefusal:
		o.strAlways("refusal", p.Refusal)
	default:
		o.str("text", p.Text)
		o.str("refusal", p.Refusal)
	}
	if u := p.ImageURL; u != nil && o.name("image_url") {
		uo := e.object(nil)
		uo.strAlways("url", u.URL)
		uo.str("detail", u.Detail)
		uo.end()
	}
	if a := p.InputAudio; a != nil && o.name("input_audio") {
		ao := e.object(nil)
		ao.strAlways("data", a.Data)
		ao.strAlways("format", a.Format)
		ao.end()
	}
	if f := p.File; f != nil && o.name("file") {
		fo := e.object(nil)
		fo.str("file_data", f.FileData)
		fo.str("file_id", f.FileID)
		fo.str("filename", f.Filename)
		fo.end()
	}
	o.end()
}

func (e *enc) toolCall(c *ToolCall) {
	o := e.object(c.Extra)
	if c.Index != nil && o.name("index") {
		e.b = strconv.AppendInt(e.b, int64(*c.Index), 10)
	}
	o.str("id", c.ID)
	o.str("type", c.Type)
	if o.name("function") {
		fo := e.object(nil)
		fo.str("name", c.Function.Name)
		fo.strAlways("arguments", c.Function.Arguments)
		fo.end()
	}
	o.end()
}

func (e *enc) tool(t *Tool) {
	o := e.object(t.Extra)
	o.str("type", t.Type)
	if o.name("function") {
		f := &t.Function
		fo := e.object(nil)
		fo.strAlways("name", f.Name)
		fo.str("description", f.Description)
		fo.raw("parameters", f.Parameters)
		fo.bool("strict", f.Strict)
		fo.end()
	}
	o.end()
}

func (e *enc) toolChoice(t ToolChoice) {
	if t.Function == "" {
		e.b = appendQuote(e.b, t.Mode)
		return
	}
	o := e.object(nil)
	o.str("type", "function")
	if o.name("function") {
		fo := e.object(nil)
		fo.str("name", t.Function)
		fo.end()
	}
	o.end()
}

func (e *enc) stop(s Stop) {
	e.list(len(s), func(i int) { e.b = appendQuote(e.b, s[i]) })
}

func (e *enc) responseFormat(f *ResponseFormat) {
	o := e.object(nil)
	o.str("type", f.Type)
	if s := f.JSONSchema; s != nil && o.name("json_schema") {
		so := e.object(nil)
		so.strAlways("name", s.Name)
		so.str("description", s.Description)
		so.raw("schema", s.Schema)
		so.bool("strict", s.Strict)
		so.end()
	}
	o.end()
}

// writeTo encodes with f and hands the bytes to a jsontext.Encoder, so
// json.Marshal on the wire types gives the same bytes as Encode.
func writeTo(je *jsontext.Encoder, f func(*enc)) error {
	var e enc
	f(&e)
	if e.err != nil {
		return e.err
	}
	return je.WriteValue(e.b)
}

// MarshalJSONTo encodes r without reflection.
func (r *Request) MarshalJSONTo(je *jsontext.Encoder) error {
	return writeTo(je, func(e *enc) { e.request(r) })
}

// MarshalJSONTo encodes m without reflection.
func (m *Message) MarshalJSONTo(je *jsontext.Encoder) error {
	return writeTo(je, func(e *enc) { e.message(m) })
}

// MarshalJSONTo writes a string, or an array when Parts is non-nil.
func (c Content) MarshalJSONTo(je *jsontext.Encoder) error {
	return writeTo(je, func(e *enc) { e.content(c) })
}

// MarshalJSONTo encodes p without reflection.
func (p *ContentPart) MarshalJSONTo(je *jsontext.Encoder) error {
	return writeTo(je, func(e *enc) { e.contentPart(p) })
}

// MarshalJSONTo encodes c without reflection.
func (c *ToolCall) MarshalJSONTo(je *jsontext.Encoder) error {
	return writeTo(je, func(e *enc) { e.toolCall(c) })
}

// MarshalJSONTo encodes t without reflection.
func (t *Tool) MarshalJSONTo(je *jsontext.Encoder) error {
	return writeTo(je, func(e *enc) { e.tool(t) })
}

// MarshalJSONTo writes the mode string or the named-function object.
func (t ToolChoice) MarshalJSONTo(je *jsontext.Encoder) error {
	return writeTo(je, func(e *enc) { e.toolChoice(t) })
}

// MarshalJSONTo writes an array of strings.
func (s Stop) MarshalJSONTo(je *jsontext.Encoder) error {
	return writeTo(je, func(e *enc) { e.stop(s) })
}

// MarshalJSONTo encodes f without reflection.
func (f *ResponseFormat) MarshalJSONTo(je *jsontext.Encoder) error {
	return writeTo(je, func(e *enc) { e.responseFormat(f) })
}

const (
	lsb = 0x0101010101010101
	msb = 0x8080808080808080
)

// dirty8 sets the high bit of each byte in x that needs escaping or is
// non-ASCII: below 0x20, '"', '\\', or >= 0x80. Only the lowest set bit is
// exact (borrows may mark later bytes), which is all appendQuote needs.
func dirty8(x uint64) uint64 {
	q := x ^ (lsb * '"')
	b := x ^ (lsb * '\\')
	return ((x-lsb*0x20)&^x | (q-lsb)&^q | (b-lsb)&^b | x) & msb
}

func load8(s string) uint64 {
	_ = s[7]
	return uint64(s[0]) | uint64(s[1])<<8 | uint64(s[2])<<16 | uint64(s[3])<<24 |
		uint64(s[4])<<32 | uint64(s[5])<<40 | uint64(s[6])<<48 | uint64(s[7])<<56
}

// appendQuote appends s as a JSON string, byte-identical to
// jsontext.AppendQuote: minimal escapes, invalid UTF-8 replaced by U+FFFD,
// no HTML or U+2028/U+2029 escaping. Clean runs are skipped 8 bytes at a
// time and copied in one append.
func appendQuote(dst []byte, s string) []byte {
	dst = append(dst, '"')
	start, i := 0, 0
	for i < len(s) {
		if i+8 <= len(s) {
			m := dirty8(load8(s[i:]))
			if m == 0 {
				i += 8
				continue
			}
			i += bits.TrailingZeros64(m) >> 3
		}
		c := s[i]
		if c >= 0x20 && c < utf8.RuneSelf && c != '"' && c != '\\' {
			i++
			continue
		}
		if c < utf8.RuneSelf {
			dst = append(dst, s[start:i]...)
			dst = appendEscaped(dst, c)
			i++
			start = i
			continue
		}
		r, n := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && n == 1 {
			dst = append(dst, s[start:i]...)
			dst = append(dst, "\ufffd"...)
			start = i + 1
		}
		i += n
	}
	dst = append(dst, s[start:]...)
	return append(dst, '"')
}

func appendEscaped(dst []byte, c byte) []byte {
	switch c {
	case '"', '\\':
		return append(dst, '\\', c)
	case '\b':
		return append(dst, '\\', 'b')
	case '\f':
		return append(dst, '\\', 'f')
	case '\n':
		return append(dst, '\\', 'n')
	case '\r':
		return append(dst, '\\', 'r')
	case '\t':
		return append(dst, '\\', 't')
	}
	const hex = "0123456789abcdef"
	return append(dst, '\\', 'u', '0', '0', hex[c>>4], hex[c&0xf])
}
