package generatecontent

import (
	"encoding/base64"
	"encoding/json/jsontext"
	"strconv"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonw"
)

// The request encoder appends straight to a byte slice with the shared
// jsonw kit, as messages and chatcompletions do.

var encodePool jsonw.Pool

// encode returns r's JSON in a pooled buffer. Call release when the bytes
// are no longer needed; the slice must not be used after that. Raw values
// (schemas, args, Extra) are compacted and their strings canonicalized, so
// the body equals json.Marshal(r) byte for byte.
func encode(r *Request, ec *fantasy.EncodeCache) (body []byte, release func(), err error) {
	eb := encodePool.Get()
	e := enc{Enc: jsonw.Enc{B: eb.Reset()}}
	st, unlock, cached := ec.Lock()
	if cached {
		e.c, _ = st.(cache)
		defer unlock()
	}
	e.request(r)
	eb.B = e.B
	eb.Done()
	put := func() { encodePool.Put(eb) }
	if e.Err != nil {
		put()
		return nil, nil, e.Err
	}
	return eb.B, put, nil
}

// enc is the shared kit with this package's writers on top. c, when set,
// writes the long lists from a fantasy.EncodeCache.
type enc struct {
	jsonw.Enc
	c cache
}

func (e *enc) request(r *Request) {
	o := e.Object(r.Extra)
	if o.Name("contents") {
		if e.c != nil {
			e.c(e, r, false)
		} else {
			e.List(len(r.Contents), func(i int) { e.content(&r.Contents[i]) })
		}
	}
	if c := r.SystemInstruction; c != nil && o.Name("systemInstruction") {
		e.content(c)
	}
	if len(r.Tools) > 0 && o.Name("tools") {
		if e.c != nil {
			e.c(e, r, true)
		} else {
			e.List(len(r.Tools), func(i int) { e.tool(&r.Tools[i]) })
		}
	}
	if c := r.ToolConfig; c != nil && o.Name("toolConfig") {
		co := e.Object(c.Extra)
		if f := c.FunctionCallingConfig; f != nil && co.Name("functionCallingConfig") {
			fo := e.Object(nil)
			fo.Str("mode", f.Mode)
			if len(f.AllowedFunctionNames) > 0 && fo.Name("allowedFunctionNames") {
				e.strings(f.AllowedFunctionNames)
			}
			fo.End()
		}
		co.End()
	}
	if g := r.GenerationConfig; g != nil && o.Name("generationConfig") {
		e.generationConfig(g)
	}
	o.Str("cachedContent", r.CachedContent)
	o.End()
}

func (e *enc) strings(s []string) {
	e.List(len(s), func(i int) { e.Str(s[i]) })
}

func (e *enc) generationConfig(g *GenerationConfig) {
	o := e.Object(g.Extra)
	o.OptInt("maxOutputTokens", int64(g.MaxOutputTokens))
	o.Float("temperature", g.Temperature)
	o.Float("topP", g.TopP)
	if g.TopK != nil {
		o.Int("topK", int64(*g.TopK))
	}
	if len(g.StopSequences) > 0 && o.Name("stopSequences") {
		e.strings(g.StopSequences)
	}
	o.Str("responseMimeType", g.ResponseMimeType)
	o.Raw("responseJsonSchema", g.ResponseJSONSchema)
	if t := g.ThinkingConfig; t != nil && o.Name("thinkingConfig") {
		to := e.Object(nil)
		to.Flag("includeThoughts", t.IncludeThoughts)
		if t.ThinkingBudget != nil {
			to.Int("thinkingBudget", int64(*t.ThinkingBudget))
		}
		to.Str("thinkingLevel", t.ThinkingLevel)
		to.End()
	}
	o.End()
}

func (e *enc) tool(t *Tool) {
	o := e.Object(t.Extra)
	if len(t.FunctionDeclarations) > 0 && o.Name("functionDeclarations") {
		e.List(len(t.FunctionDeclarations), func(i int) {
			f := &t.FunctionDeclarations[i]
			fo := e.Object(f.Extra)
			fo.StrAlways("name", f.Name)
			fo.Str("description", f.Description)
			fo.Raw("parametersJsonSchema", f.ParametersJSONSchema)
			fo.Raw("parameters", f.Parameters)
			fo.End()
		})
	}
	o.End()
}

func (e *enc) content(c *Content) {
	o := e.Object(nil)
	o.Str("role", c.Role)
	o.Key("parts")
	e.List(len(c.Parts), func(i int) { e.part(&c.Parts[i]) })
	o.End()
}

// part writes the members p sets; a part with no data member keeps its
// text member even when empty, so a signature-only part stays a text part.
func (e *enc) part(p *Part) {
	if len(p.Raw) > 0 {
		e.Raw(p.Raw)
		return
	}
	o := e.Object(p.Extra)
	if p.Text != "" || p.isText() {
		o.StrAlways("text", p.Text)
	}
	o.Flag("thought", p.Thought)
	if len(p.ThoughtSignature) > 0 && o.Name("thoughtSignature") {
		e.base64(p.ThoughtSignature)
	}
	if b := p.InlineData; b != nil && o.Name("inlineData") {
		bo := e.Object(nil)
		bo.StrAlways("mimeType", b.MimeType)
		bo.Key("data")
		e.base64(b.Data)
		bo.End()
	}
	if f := p.FileData; f != nil && o.Name("fileData") {
		fo := e.Object(nil)
		fo.Str("mimeType", f.MimeType)
		fo.StrAlways("fileUri", f.FileURI)
		fo.End()
	}
	if f := p.FunctionCall; f != nil && o.Name("functionCall") {
		fo := e.Object(f.Extra)
		fo.Str("id", f.ID)
		fo.StrAlways("name", f.Name)
		fo.Raw("args", f.Args)
		fo.End()
	}
	if f := p.FunctionResponse; f != nil && o.Name("functionResponse") {
		fo := e.Object(f.Extra)
		fo.Str("id", f.ID)
		fo.StrAlways("name", f.Name)
		switch {
		case len(f.Response) == 0 && (f.text != "" || f.isErr):
			fo.Key("response")
			ro := e.Object(nil)
			if f.isErr {
				ro.StrAlways("error", f.text)
			} else {
				ro.StrAlways("output", f.text)
			}
			ro.End()
		default:
			fo.RawOr("response", f.Response, `{"output":""}`)
		}
		fo.End()
	}
	o.End()
}

// base64 appends b as a JSON string in standard base64, the encoding
// json.Marshal uses for []byte; the SkipSignature bytes are the one exception.
func (e *enc) base64(b []byte) {
	e.B = append(e.B, '"')
	start := len(e.B)
	e.B = base64.StdEncoding.AppendEncode(e.B, b)
	if string(e.B[start:]) == skipStd {
		copy(e.B[start:], SkipSignature) // the API matches the placeholder as text
	}
	e.B = append(e.B, '"')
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

// MarshalJSONTo writes p with the same rules as request encoding.
func (p *Part) MarshalJSONTo(je *jsontext.Encoder) error {
	return writeTo(je, func(e *enc) { e.part(p) })
}

// json appends u as usageMetadata to b, for whole replies replayed as a
// stream and for every chunk of one. It takes u by value and builds the
// object by hand: the server stream encoder calls it for each chunk and
// allocates nothing doing so.
func (u UsageMetadata) json(b []byte) []byte {
	b = append(b, '{')
	first := true
	for _, c := range [...]struct {
		name string
		n    int64
	}{
		{"promptTokenCount", u.PromptTokenCount},
		{"cachedContentTokenCount", u.CachedContentTokenCount},
		{"candidatesTokenCount", u.CandidatesTokenCount},
		{"toolUsePromptTokenCount", u.ToolUsePromptTokenCount},
		{"thoughtsTokenCount", u.ThoughtsTokenCount},
		{"totalTokenCount", u.TotalTokenCount},
	} {
		if c.n == 0 {
			continue
		}
		if !first {
			b = append(b, ',')
		}
		first = false
		b = append(b, '"')
		b = append(b, c.name...)
		b = append(b, '"', ':')
		b = strconv.AppendInt(b, c.n, 10)
	}
	return append(b, '}')
}

// json returns p's encoding, for provider parts. Cold path.
func (p *Part) json() (jsontext.Value, error) {
	var e enc
	e.part(p)
	return e.B, e.Err
}
