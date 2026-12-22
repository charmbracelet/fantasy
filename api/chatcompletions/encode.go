package chatcompletions

import (
	"encoding/json/jsontext"
	"strconv"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/enccache"
	"charm.land/fantasy/v2/internal/jsonw"
)

// The request encoder appends straight to a byte slice with the shared
// jsonw kit. Tool results make bodies megabytes of string data, and
// jsontext.Encoder spent 90% of its time quoting byte by byte.

// encodePool recycles request buffers; a 1.8 MB body is otherwise
// reallocated on every agent step.
var encodePool jsonw.Pool

// pooled is an encoded request. Release returns its memory for reuse; the
// bytes must not be touched afterwards.
type pooled struct {
	b *jsonw.Buffer
}

// Bytes returns the encoded JSON.
func (b pooled) Bytes() []byte {
	if b.b == nil {
		return nil
	}
	return b.b.B
}

// Release recycles the buffer. Calling it twice, or on a zero pooled, is a no-op.
func (b *pooled) Release() {
	if b.b == nil {
		return
	}
	encodePool.Put(b.b)
	b.b = nil
}

// encode writes r into a pooled buffer in one pass, reusing what ec (which
// may be nil) kept from the last request. json.Marshal gives the same
// bytes through Request.MarshalJSONTo.
func encode(r *Request, ec *fantasy.EncodeCache) (pooled, error) {
	eb, st, unlock := enccache.Get(&encodePool, ec)
	if unlock != nil {
		defer unlock()
	}
	e := enc{Enc: jsonw.Enc{B: eb.Reset()}}
	e.c, _ = st.(cache)
	e.request(r)
	eb.B = e.B
	eb.Done()
	if e.Err != nil {
		encodePool.Put(eb)
		return pooled{}, e.Err
	}
	return pooled{b: eb}, nil
}

// appendRequest appends the JSON encoding of r to dst.
func appendRequest(dst []byte, r *Request) ([]byte, error) {
	e := enc{Enc: jsonw.Enc{B: dst}}
	e.request(r)
	return e.B, e.Err
}

// enc is the shared kit with this package's writers on top. c, when set,
// writes the messages and tools lists from a fantasy.EncodeCache.
type enc struct {
	jsonw.Enc
	c cache
}

func (e *enc) request(r *Request) {
	o := e.Object(r.Extra)
	o.StrAlways("model", r.Model)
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
	if !r.ToolChoice.IsZero() && o.Name("tool_choice") {
		e.toolChoice(r.ToolChoice)
	}
	o.Bool("parallel_tool_calls", r.ParallelToolCalls)
	o.OptInt("max_tokens", int64(r.MaxTokens))
	o.OptInt("max_completion_tokens", int64(r.MaxCompletionTokens))
	o.Float("temperature", r.Temperature)
	o.Float("top_p", r.TopP)
	o.Float("frequency_penalty", r.FrequencyPenalty)
	o.Float("presence_penalty", r.PresencePenalty)
	if r.Seed != nil && o.Name("seed") {
		e.B = strconv.AppendInt(e.B, *r.Seed, 10)
	}
	o.OptInt("n", int64(r.N))
	if len(r.Stop) > 0 && o.Name("stop") {
		e.stop(r.Stop)
	}
	o.Flag("stream", r.Stream)
	if s := r.StreamOptions; s != nil && o.Name("stream_options") {
		so := e.Object(s.Extra)
		so.Flag("include_usage", s.IncludeUsage)
		so.End()
	}
	o.Str("reasoning_effort", r.ReasoningEffort)
	if f := r.ResponseFormat; f != nil && o.Name("response_format") {
		e.responseFormat(f)
	}
	o.Str("user", r.User)
	o.End()
}

func (e *enc) message(m *Message) {
	o := e.Object(m.Extra)
	o.Str("role", m.Role)
	// A tool message needs its content even when the tool said nothing.
	if (!m.Content.IsZero() || m.Role == RoleTool) && o.Name("content") {
		e.content(m.Content)
	}
	o.Str("name", m.Name)
	o.Str("reasoning_content", m.ReasoningContent)
	o.Str("refusal", m.Refusal)
	if len(m.ToolCalls) > 0 && o.Name("tool_calls") {
		e.List(len(m.ToolCalls), func(i int) { e.toolCall(&m.ToolCalls[i]) })
	}
	o.Str("tool_call_id", m.ToolCallID)
	o.End()
}

func (e *enc) content(c Content) {
	if c.Parts == nil {
		e.B = jsonw.AppendQuote(e.B, c.Text)
		return
	}
	e.List(len(c.Parts), func(i int) { e.contentPart(&c.Parts[i]) })
}

func (e *enc) contentPart(p *ContentPart) {
	o := e.Object(p.Extra)
	o.Str("type", p.Type)
	switch p.Type {
	case PartText:
		o.StrAlways("text", p.Text)
	case PartRefusal:
		o.StrAlways("refusal", p.Refusal)
	default:
		o.Str("text", p.Text)
		o.Str("refusal", p.Refusal)
	}
	if u := p.ImageURL; u != nil && o.Name("image_url") {
		uo := e.Object(nil)
		uo.StrAlways("url", u.URL)
		uo.Str("detail", u.Detail)
		uo.End()
	}
	if a := p.InputAudio; a != nil && o.Name("input_audio") {
		ao := e.Object(nil)
		ao.StrAlways("data", a.Data)
		ao.StrAlways("format", a.Format)
		ao.End()
	}
	if f := p.File; f != nil && o.Name("file") {
		fo := e.Object(nil)
		fo.Str("file_data", f.FileData)
		fo.Str("file_id", f.FileID)
		fo.Str("filename", f.Filename)
		fo.End()
	}
	o.End()
}

func (e *enc) toolCall(c *ToolCall) {
	o := e.Object(c.Extra)
	if c.Index != nil && o.Name("index") {
		e.B = strconv.AppendInt(e.B, int64(*c.Index), 10)
	}
	o.Str("id", c.ID)
	o.Str("type", c.Type)
	if o.Name("function") {
		fo := e.Object(nil)
		fo.Str("name", c.Function.Name)
		fo.StrAlways("arguments", c.Function.Arguments)
		fo.End()
	}
	o.End()
}

func (e *enc) tool(t *Tool) {
	o := e.Object(t.Extra)
	o.Str("type", t.Type)
	if o.Name("function") {
		f := &t.Function
		fo := e.Object(nil)
		fo.StrAlways("name", f.Name)
		fo.Str("description", f.Description)
		fo.Raw("parameters", f.Parameters)
		fo.Bool("strict", f.Strict)
		fo.End()
	}
	o.End()
}

func (e *enc) toolChoice(t ToolChoice) {
	if t.Function == "" {
		e.B = jsonw.AppendQuote(e.B, t.Mode)
		return
	}
	o := e.Object(nil)
	o.Str("type", "function")
	if o.Name("function") {
		fo := e.Object(nil)
		fo.Str("name", t.Function)
		fo.End()
	}
	o.End()
}

func (e *enc) stop(s Stop) {
	e.List(len(s), func(i int) { e.B = jsonw.AppendQuote(e.B, s[i]) })
}

func (e *enc) responseFormat(f *ResponseFormat) {
	o := e.Object(nil)
	o.Str("type", f.Type)
	if s := f.JSONSchema; s != nil && o.Name("json_schema") {
		so := e.Object(nil)
		so.StrAlways("name", s.Name)
		so.Str("description", s.Description)
		so.Raw("schema", s.Schema)
		so.Bool("strict", s.Strict)
		so.End()
	}
	o.End()
}

// writeTo runs f on this package's encoder for MarshalJSONTo, so
// json.Marshal on the wire types gives the same bytes as encode.
func writeTo(je *jsontext.Encoder, f func(*enc)) error {
	var e enc
	f(&e)
	return jsonw.WriteTo(je, &e.Enc)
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
