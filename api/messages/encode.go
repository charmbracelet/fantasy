package messages

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"maps"
	"math"
	"slices"
	"strconv"
	"sync"

	"charm.land/fantasy/v2/internal/jsonw"
)

// The request encoder appends straight to a byte slice, like
// chatcompletions: jsontext.Encoder quotes byte by byte, and its reformat
// machinery cost ~60 KiB of binary.

var (
	errBadFloat = errors.New("messages: NaN or infinite number")
	errBadRaw   = errors.New("messages: invalid raw JSON value")
	errNotObj   = errors.New("messages: not a JSON object")
)

// encodePool recycles request buffers; a 1.8 MB body is otherwise
// reallocated on every agent step.
var encodePool sync.Pool

type encodeBuffer struct{ b []byte }

// Encode returns r's JSON in a pooled buffer. Call release when the bytes
// are no longer needed; the slice must not be used after that.
func Encode(r *Request) (body []byte, release func(), err error) {
	eb, _ := encodePool.Get().(*encodeBuffer)
	if eb == nil {
		eb = new(encodeBuffer)
	}
	e := enc{b: eb.b[:0]}
	e.request(r)
	eb.b = e.b
	put := func() {
		if cap(eb.b) <= 64<<20 {
			encodePool.Put(eb)
		}
	}
	if e.err != nil {
		put()
		return nil, nil, e.err
	}
	return eb.b, put, nil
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

// raw appends a caller-supplied value verbatim (schemas, tool input, Extra)
// once it is known to be valid JSON.
func (e *enc) raw(v jsontext.Value) {
	if !v.IsValid(jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true)) {
		e.fail(errBadRaw)
		return
	}
	e.b = append(e.b, v...)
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
	o.e.b = jsonw.AppendQuote(o.e.b, k)
	o.e.b = append(o.e.b, ':')
}

func (o *obj) str(k, v string) {
	if v != "" {
		o.strAlways(k, v)
	}
}

func (o *obj) strAlways(k, v string) {
	if o.name(k) {
		o.e.b = jsonw.AppendQuote(o.e.b, v)
	}
}

func (o *obj) int(k string, v int64) {
	if o.name(k) {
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

func (o *obj) flag(k string, v bool) {
	if v && o.name(k) {
		o.e.b = append(o.e.b, "true"...)
	}
}

// raw writes v, or def when v is empty.
func (o *obj) raw(k string, v jsontext.Value, def string) {
	if !o.name(k) {
		return
	}
	if len(v) == 0 {
		v = jsontext.Value(def)
	}
	o.e.raw(v)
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

// request writes r in one pass. Members of r.Extra replace modeled members
// of the same name.
func (e *enc) request(r *Request) {
	o := e.object(r.Extra)
	o.str("model", r.Model)
	o.int("max_tokens", int64(r.MaxTokens))
	if len(r.System) > 0 && o.name("system") {
		e.content(r.System)
	}
	if o.name("messages") {
		e.list(len(r.Messages), func(i int) {
			m := &r.Messages[i]
			mo := e.object(nil)
			mo.strAlways("role", m.Role)
			mo.key("content")
			e.content(m.Content)
			mo.end()
		})
	}
	if len(r.Tools) > 0 && o.name("tools") {
		e.list(len(r.Tools), func(i int) { e.tool(&r.Tools[i]) })
	}
	if c := r.ToolChoice; c != nil && o.name("tool_choice") {
		co := e.object(nil)
		co.strAlways("type", c.Type)
		co.str("name", c.Name)
		co.flag("disable_parallel_tool_use", c.DisableParallelToolUse)
		co.end()
	}
	o.float("temperature", r.Temperature)
	o.float("top_p", r.TopP)
	if r.TopK != nil {
		o.int("top_k", int64(*r.TopK))
	}
	if len(r.StopSequences) > 0 && o.name("stop_sequences") {
		e.list(len(r.StopSequences), func(i int) { e.b = jsonw.AppendQuote(e.b, r.StopSequences[i]) })
	}
	o.flag("stream", r.Stream)
	if t := r.Thinking; t != nil && o.name("thinking") {
		to := e.object(nil)
		to.strAlways("type", t.Type)
		if t.BudgetTokens != 0 {
			to.int("budget_tokens", int64(t.BudgetTokens))
		}
		to.str("display", t.Display)
		to.end()
	}
	if c := r.OutputConfig; c != nil && o.name("output_config") {
		co := e.object(nil)
		co.str("effort", c.Effort)
		if f := c.Format; f != nil {
			co.key("format")
			fo := e.object(nil)
			fo.strAlways("type", f.Type)
			fo.raw("schema", f.Schema, "{}")
			fo.end()
		}
		co.end()
	}
	if m := r.Metadata; m != nil && o.name("metadata") {
		mo := e.object(nil)
		mo.str("user_id", m.UserID)
		mo.end()
	}
	o.end()
}

func (e *enc) tool(t *Tool) {
	o := e.object(t.Extra)
	o.str("type", t.Type)
	o.strAlways("name", t.Name)
	o.str("description", t.Description)
	if len(t.InputSchema) > 0 || t.Type == "" {
		o.raw("input_schema", t.InputSchema, `{"type":"object"}`)
	}
	e.cache(&o, t.CacheControl)
	o.end()
}

func (e *enc) cache(o *obj, c *CacheControl) {
	if c != nil && o.name("cache_control") {
		e.cacheControl(c)
	}
}

func (e *enc) cacheControl(c *CacheControl) {
	co := e.object(nil)
	co.strAlways("type", c.Type)
	co.str("ttl", c.TTL)
	co.end()
}

// json returns c as a JSON object.
func (c *CacheControl) json() jsontext.Value {
	var e enc
	e.cacheControl(c)
	return e.b
}

func (e *enc) content(c Content) {
	e.list(len(c), func(i int) { e.block(&c[i]) })
}

// block writes the members b's type needs plus any other non-zero ones,
// so unmodeled combinations still round-trip.
func (e *enc) block(b *ContentBlock) {
	if len(b.Raw) > 0 {
		e.raw(b.Raw)
		return
	}
	o := e.object(b.Extra)
	o.strAlways("type", b.Type)
	if b.Text != "" || b.Type == BlockText {
		o.strAlways("text", b.Text)
	}
	if s := b.Source; s != nil && o.name("source") {
		so := e.object(s.Extra)
		so.strAlways("type", s.Type)
		so.str("media_type", s.MediaType)
		so.str("data", s.Data)
		so.str("url", s.URL)
		so.end()
	}
	o.str("title", b.Title)
	o.str("context", b.Context)
	if b.Type == BlockThinking {
		// Both are required, even when display is omitted and text is empty.
		o.strAlways("thinking", b.Thinking)
		o.strAlways("signature", b.Signature)
	} else {
		o.str("thinking", b.Thinking)
		o.str("signature", b.Signature)
	}
	o.str("data", b.Data)
	o.str("id", b.ID)
	o.str("name", b.Name)
	if len(b.Input) > 0 || b.Type == BlockToolUse {
		o.raw("input", b.Input, "{}")
	}
	o.str("tool_use_id", b.ToolUseID)
	if len(b.Content) > 0 && o.name("content") {
		e.content(b.Content)
	}
	o.flag("is_error", b.IsError)
	e.cache(&o, b.CacheControl)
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

// MarshalJSONTo writes r with the same rules as Encode.
func (r *Request) MarshalJSONTo(je *jsontext.Encoder) error {
	return writeTo(je, func(e *enc) { e.request(r) })
}

// MarshalJSONTo writes b with the same rules as request encoding.
func (b *ContentBlock) MarshalJSONTo(je *jsontext.Encoder) error {
	return writeTo(je, func(e *enc) { e.block(b) })
}

// MarshalJSONTo writes c as an array.
func (c Content) MarshalJSONTo(je *jsontext.Encoder) error {
	return writeTo(je, func(e *enc) { e.content(c) })
}

// setMember returns obj with member name set to val, keeping the other
// members and their order. Cold path: provider blocks and cache hints.
func setMember(obj jsontext.Value, name string, val jsontext.Value) (jsontext.Value, error) {
	d := jsontext.NewDecoder(bytes.NewReader(obj))
	if t, err := d.ReadToken(); err != nil || t.Kind() != '{' {
		return nil, errNotObj
	}
	e := enc{b: make([]byte, 0, len(obj)+len(val)+len(name)+4)}
	o := e.object(nil)
	set := false
	for d.PeekKind() != '}' {
		k, err := d.ReadToken()
		if err != nil {
			return nil, err
		}
		key := k.String()
		v, err := d.ReadValue()
		if err != nil {
			return nil, err
		}
		if key == name {
			v, set = val, true
		}
		o.key(key)
		e.raw(v)
	}
	if !set {
		o.key(name)
		e.raw(val)
	}
	o.end()
	return e.b, e.err
}
