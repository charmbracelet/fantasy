package messages

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"sync"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonw"
)

// The request encoder appends straight to a byte slice with the shared
// jsonw kit, like chatcompletions: jsontext.Encoder quotes byte by byte,
// and its token machinery cost ~60 KiB of binary.

var errNotObj = errors.New("messages: not a JSON object")

// encodePool recycles request buffers; a 1.8 MB body is otherwise
// reallocated on every agent step.
var encodePool sync.Pool

type encodeBuffer struct{ b []byte }

// encode returns r's JSON in a pooled buffer, reusing what ec (which may
// be nil) kept from the last request. Call release when the bytes are no
// longer needed; the slice must not be used after that. Raw values
// (schemas, tool input, Extra) are compacted and their strings
// canonicalized, so the body equals json.Marshal(r) byte for byte.
func encode(r *Request, ec *fantasy.EncodeCache) (body []byte, release func(), err error) {
	eb, _ := encodePool.Get().(*encodeBuffer)
	if eb == nil {
		eb = new(encodeBuffer)
	}
	e := enc{Enc: jsonw.Enc{B: eb.b[:0]}}
	st, unlock, cached := ec.Lock()
	if cached {
		e.c, _ = st.(cache)
		defer unlock()
	}
	e.request(r)
	eb.b = e.B
	put := func() {
		if cap(eb.b) <= 64<<20 {
			encodePool.Put(eb)
		}
	}
	if e.Err != nil {
		put()
		return nil, nil, e.Err
	}
	return eb.b, put, nil
}

// enc is the shared kit with this package's writers on top. c, when set,
// writes the messages and tools lists from a fantasy.EncodeCache.
type enc struct {
	jsonw.Enc
	c cache
}

// request writes r in one pass. Members of r.Extra replace modeled members
// of the same name.
func (e *enc) request(r *Request) {
	o := e.Object(r.Extra)
	o.Str("model", r.Model)
	o.Int("max_tokens", int64(r.MaxTokens))
	if len(r.System) > 0 && o.Name("system") {
		e.content(r.System)
	}
	if o.Name("messages") {
		if e.c != nil {
			e.c(e, r, false)
		} else {
			e.List(len(r.Messages), func(i int) { e.message(&r.Messages[i]) })
		}
	}
	if len(r.Tools) > 0 && o.Name("tools") {
		if e.c != nil {
			e.c(e, r, true)
		} else {
			e.List(len(r.Tools), func(i int) { e.tool(&r.Tools[i]) })
		}
	}
	if c := r.ToolChoice; c != nil && o.Name("tool_choice") {
		co := e.Object(nil)
		co.StrAlways("type", c.Type)
		co.Str("name", c.Name)
		co.Flag("disable_parallel_tool_use", c.DisableParallelToolUse)
		co.End()
	}
	o.Float("temperature", r.Temperature)
	o.Float("top_p", r.TopP)
	if r.TopK != nil {
		o.Int("top_k", int64(*r.TopK))
	}
	if len(r.StopSequences) > 0 && o.Name("stop_sequences") {
		e.List(len(r.StopSequences), func(i int) { e.B = jsonw.AppendQuote(e.B, r.StopSequences[i]) })
	}
	o.Flag("stream", r.Stream)
	if t := r.Thinking; t != nil && o.Name("thinking") {
		to := e.Object(nil)
		to.StrAlways("type", t.Type)
		if t.BudgetTokens != 0 {
			to.Int("budget_tokens", int64(t.BudgetTokens))
		}
		to.Str("display", t.Display)
		to.End()
	}
	if c := r.OutputConfig; c != nil && o.Name("output_config") {
		co := e.Object(nil)
		co.Str("effort", c.Effort)
		if f := c.Format; f != nil {
			co.Key("format")
			fo := e.Object(nil)
			fo.StrAlways("type", f.Type)
			fo.RawOr("schema", f.Schema, "{}")
			fo.End()
		}
		co.End()
	}
	if m := r.Metadata; m != nil && o.Name("metadata") {
		mo := e.Object(nil)
		mo.Str("user_id", m.UserID)
		mo.End()
	}
	o.End()
}

func (e *enc) message(m *Message) {
	mo := e.Object(nil)
	mo.StrAlways("role", m.Role)
	mo.Key("content")
	e.content(m.Content)
	mo.End()
}

func (e *enc) tool(t *Tool) {
	o := e.Object(t.Extra)
	o.Str("type", t.Type)
	o.StrAlways("name", t.Name)
	o.Str("description", t.Description)
	if len(t.InputSchema) > 0 || t.Type == "" {
		o.RawOr("input_schema", t.InputSchema, `{"type":"object"}`)
	}
	e.cache(&o, t.CacheControl)
	o.End()
}

func (e *enc) cache(o *jsonw.Obj, c *CacheControl) {
	if c != nil && o.Name("cache_control") {
		e.cacheControl(c)
	}
}

func (e *enc) cacheControl(c *CacheControl) {
	co := e.Object(nil)
	co.StrAlways("type", c.Type)
	co.Str("ttl", c.TTL)
	co.End()
}

// json returns c as a JSON object.
func (c *CacheControl) json() jsontext.Value {
	var e enc
	e.cacheControl(c)
	return e.B
}

func (e *enc) content(c Content) {
	e.List(len(c), func(i int) { e.block(&c[i]) })
}

// block writes the members b's type needs plus any other non-zero ones,
// so unmodeled combinations still round-trip.
func (e *enc) block(b *ContentBlock) {
	if len(b.Raw) > 0 {
		e.Raw(b.Raw)
		return
	}
	o := e.Object(b.Extra)
	o.StrAlways("type", b.Type)
	if b.Text != "" || b.Type == BlockText {
		o.StrAlways("text", b.Text)
	}
	if s := b.Source; s != nil && o.Name("source") {
		so := e.Object(s.Extra)
		so.StrAlways("type", s.Type)
		so.Str("media_type", s.MediaType)
		so.Str("data", s.Data)
		so.Str("url", s.URL)
		so.End()
	}
	o.Str("title", b.Title)
	o.Str("context", b.Context)
	if b.Type == BlockThinking {
		// Both are required, even when display is omitted and text is empty.
		o.StrAlways("thinking", b.Thinking)
		o.StrAlways("signature", b.Signature)
	} else {
		o.Str("thinking", b.Thinking)
		o.Str("signature", b.Signature)
	}
	o.Str("data", b.Data)
	o.Str("id", b.ID)
	o.Str("name", b.Name)
	if len(b.Input) > 0 || b.Type == BlockToolUse {
		o.RawOr("input", b.Input, "{}")
	}
	o.Str("tool_use_id", b.ToolUseID)
	if len(b.Content) > 0 && o.Name("content") {
		e.content(b.Content)
	}
	o.Flag("is_error", b.IsError)
	e.cache(&o, b.CacheControl)
	o.End()
}

// writeTo runs f on this package's encoder for MarshalJSONTo.
func writeTo(je *jsontext.Encoder, f func(*enc)) error {
	var e enc
	f(&e)
	return jsonw.WriteTo(je, &e.Enc)
}

// MarshalJSONTo writes r as the client sends it.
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
	e := enc{Enc: jsonw.Enc{B: make([]byte, 0, len(obj)+len(val)+len(name)+4)}}
	o := e.Object(nil)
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
		o.Key(key)
		e.Raw(v)
	}
	if !set {
		o.Key(name)
		e.Raw(val)
	}
	o.End()
	return e.B, e.Err
}
