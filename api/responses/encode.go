package responses

import (
	"encoding/json/jsontext"
	"sync"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonw"
)

// The request encoder appends straight to a pooled byte slice with the
// shared jsonw kit, like messages and chatcompletions.

var encodePool sync.Pool

type encodeBuffer struct{ b []byte }

// encode returns r's JSON in a pooled buffer. Call release when the bytes
// are no longer needed; the slice must not be used after that. Raw values
// are compacted and canonicalized, so the body equals json.Marshal(r).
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

func (e *enc) request(r *Request) {
	o := e.Object(r.Extra)
	o.Str("model", r.Model)
	o.Str("instructions", r.Instructions)
	if o.Name("input") {
		if e.c != nil {
			e.c(e, r, false)
		} else {
			e.List(len(r.Input), func(i int) { e.item(&r.Input[i]) })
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
		e.toolChoice(c)
	}
	o.Bool("parallel_tool_calls", r.ParallelToolCalls)
	o.OptInt("max_output_tokens", int64(r.MaxOutputTokens))
	o.OptInt("max_tool_calls", int64(r.MaxToolCalls))
	o.Float("temperature", r.Temperature)
	o.Float("top_p", r.TopP)
	if rs := r.Reasoning; rs != nil && o.Name("reasoning") {
		ro := e.Object(nil)
		ro.Str("effort", rs.Effort)
		ro.Str("summary", rs.Summary)
		ro.End()
	}
	if t := r.Text; t != nil && o.Name("text") {
		e.text(t)
	}
	if len(r.Include) > 0 && o.Name("include") {
		e.List(len(r.Include), func(i int) { e.Str(r.Include[i]) })
	}
	o.Bool("store", r.Store)
	o.Str("previous_response_id", r.PreviousResponseID)
	o.Str("user", r.User)
	o.Str("safety_identifier", r.SafetyIdentifier)
	o.Str("prompt_cache_key", r.PromptCacheKey)
	o.Str("service_tier", r.ServiceTier)
	o.Flag("stream", r.Stream)
	o.End()
}

// item writes the members it.Type needs plus any other non-zero ones, so
// unmodeled combinations still round-trip.
func (e *enc) item(it *Item) {
	if len(it.Raw) > 0 {
		e.Raw(it.Raw)
		return
	}
	o := e.Object(it.Extra)
	o.Str("type", it.Type)
	o.Str("id", it.ID)
	o.Str("role", it.Role)
	if !it.Content.IsZero() && o.Name("content") {
		e.content(it.Content)
	}
	o.Str("status", it.Status)
	o.Str("call_id", it.CallID)
	o.Str("name", it.Name)
	if it.Arguments != "" || it.Type == ItemFunctionCall {
		o.StrAlways("arguments", it.Arguments)
	}
	if !it.Output.IsZero() || it.Type == ItemFunctionCallOutput {
		if o.Name("output") {
			e.content(it.Output)
		}
	}
	if (it.Summary != nil || it.Type == ItemReasoning) && o.Name("summary") {
		e.parts(it.Summary) // required on reasoning items, even empty
	}
	o.Str("encrypted_content", it.EncryptedContent)
	o.End()
}

func (e *enc) content(c Content) {
	if c.Parts == nil {
		e.Str(c.Text)
		return
	}
	e.parts(c.Parts)
}

func (e *enc) parts(ps []ContentPart) {
	e.List(len(ps), func(i int) { e.part(&ps[i]) })
}

func (e *enc) part(p *ContentPart) {
	o := e.Object(p.Extra)
	o.StrAlways("type", p.Type)
	switch p.Type {
	case PartInputText, PartOutputText, PartSummaryText, PartReasoningText:
		o.StrAlways("text", p.Text)
	default:
		o.Str("text", p.Text)
	}
	o.Str("refusal", p.Refusal)
	o.Str("image_url", p.ImageURL)
	o.Str("detail", p.Detail)
	o.Str("file_id", p.FileID)
	o.Str("file_data", p.FileData)
	o.Str("file_url", p.FileURL)
	o.Str("filename", p.Filename)
	o.End()
}

func (e *enc) tool(t *Tool) {
	o := e.Object(t.Extra)
	o.StrAlways("type", t.Type)
	o.Str("name", t.Name)
	o.Str("description", t.Description)
	if len(t.Parameters) > 0 || t.Type == "function" {
		o.RawOr("parameters", t.Parameters, `{"type":"object","properties":{}}`)
	}
	o.Bool("strict", t.Strict)
	o.End()
}

func (e *enc) toolChoice(c *ToolChoice) {
	switch {
	case c.Name != "":
		o := e.Object(nil)
		o.StrAlways("type", "function")
		o.StrAlways("name", c.Name)
		o.End()
	case c.Type != "":
		o := e.Object(nil)
		o.StrAlways("type", c.Type)
		o.End()
	default:
		e.Str(c.Mode)
	}
}

func (e *enc) text(t *Text) {
	o := e.Object(nil)
	if f := t.Format; f != nil && o.Name("format") {
		fo := e.Object(nil)
		fo.StrAlways("type", f.Type)
		fo.Str("name", f.Name)
		fo.Str("description", f.Description)
		fo.Raw("schema", f.Schema)
		fo.Bool("strict", f.Strict)
		fo.End()
	}
	o.Str("verbosity", t.Verbosity)
	o.End()
}

func writeTo(je *jsontext.Encoder, f func(*enc)) error {
	var e enc
	f(&e)
	return jsonw.WriteTo(je, &e.Enc)
}

// MarshalJSONTo writes r as the client sends it.
func (r *Request) MarshalJSONTo(je *jsontext.Encoder) error {
	return writeTo(je, func(e *enc) { e.request(r) })
}

// MarshalJSONTo writes it with the same rules as request encoding.
func (it *Item) MarshalJSONTo(je *jsontext.Encoder) error {
	return writeTo(je, func(e *enc) { e.item(it) })
}

// MarshalJSONTo writes a string, or an array when Parts is non-nil.
func (c Content) MarshalJSONTo(je *jsontext.Encoder) error {
	return writeTo(je, func(e *enc) { e.content(c) })
}

// MarshalJSONTo writes the mode string or the tool object.
func (c ToolChoice) MarshalJSONTo(je *jsontext.Encoder) error {
	return writeTo(je, func(e *enc) { e.toolChoice(&c) })
}
