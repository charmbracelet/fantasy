package converse

import (
	"encoding/base64"
	"encoding/json/jsontext"
	"sync"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonw"
)

// encodePool recycles request buffers; a large agent history is otherwise
// reallocated on every step.
var encodePool sync.Pool

type encodeBuffer struct{ b []byte }

// encode returns r's JSON in a pooled buffer. Call release when the bytes
// are no longer needed; the slice must not be used after that. The body
// equals json.Marshal(r) byte for byte.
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
// writes the long lists from a fantasy.EncodeCache.
type enc struct {
	jsonw.Enc
	c cache
}

// request writes r in one pass. Members of r.Extra replace modeled members
// of the same name.
func (e *enc) request(r *Request) {
	o := e.Object(r.Extra)
	if o.Name("messages") {
		if e.c != nil {
			e.c(e, r, false)
		} else {
			e.List(len(r.Messages), func(i int) { e.message(&r.Messages[i]) })
		}
	}
	if len(r.System) > 0 && o.Name("system") {
		e.List(len(r.System), func(i int) { e.system(&r.System[i]) })
	}
	if c := r.InferenceConfig; c != nil && o.Name("inferenceConfig") {
		co := e.Object(nil)
		co.OptInt("maxTokens", int64(c.MaxTokens))
		co.Float("temperature", c.Temperature)
		co.Float("topP", c.TopP)
		if len(c.StopSequences) > 0 {
			co.Key("stopSequences")
			e.strings(c.StopSequences)
		}
		co.End()
	}
	if r.ToolConfig != nil && o.Name("toolConfig") {
		e.toolConfig(r)
	}
	if len(r.AdditionalModelRequestFields) > 0 && o.Name("additionalModelRequestFields") {
		fo := e.Object(r.AdditionalModelRequestFields) // members in sorted order
		fo.End()
	}
	if c := r.OutputConfig; c != nil && o.Name("outputConfig") {
		co := e.Object(nil)
		if f := c.TextFormat; f != nil {
			co.Key("textFormat")
			fo := e.Object(nil)
			fo.StrAlways("type", f.Type)
			fo.Key("structure")
			so := e.Object(nil)
			so.Key("jsonSchema")
			s := &f.Structure.JSONSchema
			jo := e.Object(nil)
			jo.StrAlways("schema", s.Schema)
			jo.Str("name", s.Name)
			jo.Str("description", s.Description)
			jo.End()
			so.End()
			fo.End()
		}
		co.End()
	}
	o.End()
}

func (e *enc) message(m *Message) {
	mo := e.Object(nil)
	mo.StrAlways("role", m.Role)
	mo.Key("content")
	e.List(len(m.Content), func(j int) { e.block(&m.Content[j]) })
	mo.End()
}

func (e *enc) tool(t *Tool) {
	to := e.Object(t.Extra)
	if s := t.ToolSpec; s != nil && to.Name("toolSpec") {
		so := e.Object(s.Extra)
		so.StrAlways("name", s.Name)
		so.Str("description", s.Description)
		so.Key("inputSchema")
		io := e.Object(nil)
		io.RawOr("json", s.InputSchema.JSON, defaultToolSchema)
		io.End()
		so.End()
	}
	e.cachePoint(&to, t.CachePoint)
	to.End()
}

func (e *enc) strings(s []string) {
	e.List(len(s), func(i int) { e.Str(s[i]) })
}

func (e *enc) bytes(b []byte) {
	e.B = append(e.B, '"')
	e.B = base64.StdEncoding.AppendEncode(e.B, b)
	e.B = append(e.B, '"')
}

// toolConfig writes r.ToolConfig; it takes r for the cache's sake.
func (e *enc) toolConfig(r *Request) {
	c := r.ToolConfig
	o := e.Object(nil)
	o.Key("tools")
	if e.c != nil {
		e.c(e, r, true)
	} else {
		e.List(len(c.Tools), func(i int) { e.tool(&c.Tools[i]) })
	}
	if tc := c.ToolChoice; tc != nil {
		o.Key("toolChoice")
		co := e.Object(nil)
		if tc.Auto != nil {
			co.Key("auto")
			e.B = append(e.B, "{}"...)
		}
		if tc.Any != nil {
			co.Key("any")
			e.B = append(e.B, "{}"...)
		}
		if tc.Tool != nil {
			co.Key("tool")
			no := e.Object(nil)
			no.StrAlways("name", tc.Tool.Name)
			no.End()
		}
		co.End()
	}
	o.End()
}

const defaultToolSchema = `{"type":"object"}`

func (e *enc) cachePoint(o *jsonw.Obj, c *CachePoint) {
	if c == nil || !o.Name("cachePoint") {
		return
	}
	co := e.Object(nil)
	co.StrAlways("type", c.Type)
	co.Str("ttl", c.TTL)
	co.End()
}

func (e *enc) system(b *SystemBlock) {
	o := e.Object(b.Extra)
	if b.Text != "" || (len(b.GuardContent) == 0 && b.CachePoint == nil && len(b.Extra) == 0) {
		o.StrAlways("text", b.Text)
	}
	o.Raw("guardContent", b.GuardContent)
	e.cachePoint(&o, b.CachePoint)
	o.End()
}

// block writes every set member; a block with none is an empty text block,
// matching how the union decodes.
func (e *enc) block(b *ContentBlock) {
	o := e.Object(b.Extra)
	if b.Text != "" || b.isText() {
		o.StrAlways("text", b.Text)
	}
	if b.Image != nil && o.Name("image") {
		e.image(b.Image)
	}
	if b.Document != nil && o.Name("document") {
		e.document(b.Document)
	}
	if t := b.ToolUse; t != nil && o.Name("toolUse") {
		to := e.Object(nil)
		to.StrAlways("toolUseId", t.ToolUseID)
		to.StrAlways("name", t.Name)
		to.RawOr("input", t.Input, "{}")
		to.Str("type", t.Type)
		to.End()
	}
	if t := b.ToolResult; t != nil && o.Name("toolResult") {
		to := e.Object(nil)
		to.StrAlways("toolUseId", t.ToolUseID)
		to.Key("content")
		e.List(len(t.Content), func(i int) { e.resultContent(&t.Content[i]) })
		to.Str("status", t.Status)
		to.Str("type", t.Type)
		to.End()
	}
	if r := b.ReasoningContent; r != nil && o.Name("reasoningContent") {
		ro := e.Object(nil)
		if t := r.ReasoningText; t != nil {
			ro.Key("reasoningText")
			to := e.Object(nil)
			to.StrAlways("text", t.Text)
			to.Str("signature", t.Signature)
			to.End()
		}
		if len(r.RedactedContent) > 0 {
			ro.Key("redactedContent")
			e.bytes(r.RedactedContent)
		}
		ro.End()
	}
	e.cachePoint(&o, b.CachePoint)
	o.End()
}

func (e *enc) resultContent(c *ToolResultContent) {
	o := e.Object(c.Extra)
	if c.Text != "" || (len(c.JSON) == 0 && c.Image == nil && c.Document == nil && len(c.Extra) == 0) {
		o.StrAlways("text", c.Text)
	}
	o.Raw("json", c.JSON)
	if c.Image != nil && o.Name("image") {
		e.image(c.Image)
	}
	if c.Document != nil && o.Name("document") {
		e.document(c.Document)
	}
	o.End()
}

func (e *enc) image(m *ImageBlock) {
	o := e.Object(nil)
	o.StrAlways("format", m.Format)
	o.Key("source")
	so := e.Object(nil)
	if len(m.Source.Bytes) > 0 {
		so.Key("bytes")
		e.bytes(m.Source.Bytes)
	}
	e.s3(&so, m.Source.S3Location)
	so.End()
	o.End()
}

func (e *enc) document(d *DocumentBlock) {
	o := e.Object(nil)
	o.Str("format", d.Format)
	o.StrAlways("name", d.Name)
	o.Key("source")
	so := e.Object(nil)
	if len(d.Source.Bytes) > 0 {
		so.Key("bytes")
		e.bytes(d.Source.Bytes)
	}
	so.Str("text", d.Source.Text)
	e.s3(&so, d.Source.S3Location)
	so.End()
	o.End()
}

func (e *enc) s3(o *jsonw.Obj, l *S3Location) {
	if l == nil {
		return
	}
	o.Key("s3Location")
	lo := e.Object(nil)
	lo.StrAlways("uri", l.URI)
	lo.Str("bucketOwner", l.BucketOwner)
	lo.End()
}

func writeTo(je *jsontext.Encoder, f func(*enc)) error {
	var e enc
	f(&e)
	return jsonw.WriteTo(je, &e.Enc)
}

// MarshalJSONTo writes r with the same rules as the client.
func (r *Request) MarshalJSONTo(je *jsontext.Encoder) error {
	return writeTo(je, func(e *enc) { e.request(r) })
}

// MarshalJSONTo writes b with the same rules as request encoding.
func (b *ContentBlock) MarshalJSONTo(je *jsontext.Encoder) error {
	return writeTo(je, func(e *enc) { e.block(b) })
}
