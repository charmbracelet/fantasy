package messages

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"maps"
	"slices"
	"sync"
)

// encoder is pooled: the body buffer and jsontext state are reused.
type encoder struct {
	buf bytes.Buffer
	enc *jsontext.Encoder
}

var encoders sync.Pool

// Names never repeat by construction, so the duplicate check is skipped;
// invalid UTF-8 in tool output becomes U+FFFD instead of failing the call.
func getEncoder() *encoder {
	e, ok := encoders.Get().(*encoder)
	if !ok {
		e = &encoder{enc: new(jsontext.Encoder)}
	}
	e.buf.Reset()
	e.enc.Reset(&e.buf, jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	return e
}

// putEncoder returns e to the pool unless its buffer is unusually large.
func putEncoder(e *encoder) {
	if e.buf.Cap() > 64<<20 {
		return
	}
	encoders.Put(e)
}

// Encode returns r's JSON in a pooled buffer. Call release when the bytes
// are no longer needed; the slice must not be used after that.
func Encode(r *Request) (body []byte, release func(), err error) {
	e := getEncoder()
	if err := r.MarshalJSONTo(e.enc); err != nil {
		putEncoder(e)
		return nil, nil, err
	}
	return bytes.TrimSuffix(e.buf.Bytes(), []byte("\n")), func() { putEncoder(e) }, nil
}

// writer wraps an Encoder and keeps the first error, so writers read linearly.
type writer struct {
	e   *jsontext.Encoder
	err error
}

func (w *writer) tok(t jsontext.Token) {
	if w.err == nil {
		w.err = w.e.WriteToken(t)
	}
}

func (w *writer) val(v jsontext.Value) {
	if w.err == nil {
		w.err = w.e.WriteValue(v)
	}
}

func (w *writer) name(n string) { w.tok(jsontext.String(n)) }

func (w *writer) str(n, s string) {
	w.tok(jsontext.String(n))
	w.tok(jsontext.String(s))
}

func (w *writer) optStr(n, s string) {
	if s != "" {
		w.str(n, s)
	}
}

func (w *writer) int(n string, i int64) {
	w.tok(jsontext.String(n))
	w.tok(jsontext.Int(i))
}

// raw writes v, or def when v is empty.
func (w *writer) raw(n string, v jsontext.Value, def string) {
	w.tok(jsontext.String(n))
	if len(v) == 0 {
		v = jsontext.Value(def)
	}
	w.val(v)
}

func (w *writer) extra(m map[string]jsontext.Value) {
	if len(m) == 0 {
		return
	}
	for _, k := range slices.Sorted(maps.Keys(m)) {
		w.raw(k, m[k], "null")
	}
}

// MarshalJSONTo writes r in one pass. Members of r.Extra replace modeled
// members of the same name.
func (r *Request) MarshalJSONTo(enc *jsontext.Encoder) error {
	w := &writer{e: enc}
	has := func(n string) bool {
		_, ok := r.Extra[n]
		return ok
	}
	w.tok(jsontext.BeginObject)
	if r.Model != "" && !has("model") {
		w.str("model", r.Model)
	}
	if !has("max_tokens") {
		w.int("max_tokens", int64(r.MaxTokens))
	}
	if len(r.System) > 0 && !has("system") {
		w.name("system")
		w.content(r.System)
	}
	if !has("messages") {
		w.name("messages")
		w.tok(jsontext.BeginArray)
		for i := range r.Messages {
			m := &r.Messages[i]
			w.tok(jsontext.BeginObject)
			w.str("role", m.Role)
			w.name("content")
			w.content(m.Content)
			w.tok(jsontext.EndObject)
		}
		w.tok(jsontext.EndArray)
	}
	if len(r.Tools) > 0 && !has("tools") {
		w.name("tools")
		w.tok(jsontext.BeginArray)
		for i := range r.Tools {
			w.tool(&r.Tools[i])
		}
		w.tok(jsontext.EndArray)
	}
	if c := r.ToolChoice; c != nil && !has("tool_choice") {
		w.name("tool_choice")
		w.tok(jsontext.BeginObject)
		w.str("type", c.Type)
		w.optStr("name", c.Name)
		if c.DisableParallelToolUse {
			w.name("disable_parallel_tool_use")
			w.tok(jsontext.True)
		}
		w.tok(jsontext.EndObject)
	}
	if r.Temperature != nil && !has("temperature") {
		w.name("temperature")
		w.tok(jsontext.Float(*r.Temperature))
	}
	if r.TopP != nil && !has("top_p") {
		w.name("top_p")
		w.tok(jsontext.Float(*r.TopP))
	}
	if r.TopK != nil && !has("top_k") {
		w.int("top_k", int64(*r.TopK))
	}
	if len(r.StopSequences) > 0 && !has("stop_sequences") {
		w.name("stop_sequences")
		w.tok(jsontext.BeginArray)
		for _, s := range r.StopSequences {
			w.tok(jsontext.String(s))
		}
		w.tok(jsontext.EndArray)
	}
	if r.Stream && !has("stream") {
		w.name("stream")
		w.tok(jsontext.True)
	}
	if t := r.Thinking; t != nil && !has("thinking") {
		w.name("thinking")
		w.tok(jsontext.BeginObject)
		w.str("type", t.Type)
		if t.BudgetTokens != 0 {
			w.int("budget_tokens", int64(t.BudgetTokens))
		}
		w.optStr("display", t.Display)
		w.tok(jsontext.EndObject)
	}
	if o := r.OutputConfig; o != nil && !has("output_config") {
		w.name("output_config")
		w.tok(jsontext.BeginObject)
		w.optStr("effort", o.Effort)
		if f := o.Format; f != nil {
			w.name("format")
			w.tok(jsontext.BeginObject)
			w.str("type", f.Type)
			w.raw("schema", f.Schema, "{}")
			w.tok(jsontext.EndObject)
		}
		w.tok(jsontext.EndObject)
	}
	if m := r.Metadata; m != nil && !has("metadata") {
		w.name("metadata")
		w.tok(jsontext.BeginObject)
		w.optStr("user_id", m.UserID)
		w.tok(jsontext.EndObject)
	}
	w.extra(r.Extra)
	w.tok(jsontext.EndObject)
	return w.err
}

func (w *writer) tool(t *Tool) {
	w.tok(jsontext.BeginObject)
	w.optStr("type", t.Type)
	w.str("name", t.Name)
	w.optStr("description", t.Description)
	if len(t.InputSchema) > 0 || t.Type == "" {
		w.raw("input_schema", t.InputSchema, `{"type":"object"}`)
	}
	w.cache(t.CacheControl)
	w.extra(t.Extra)
	w.tok(jsontext.EndObject)
}

func (w *writer) cache(c *CacheControl) {
	if c == nil {
		return
	}
	w.name("cache_control")
	w.tok(jsontext.BeginObject)
	w.str("type", c.Type)
	w.optStr("ttl", c.TTL)
	w.tok(jsontext.EndObject)
}

func (w *writer) content(c Content) {
	w.tok(jsontext.BeginArray)
	for i := range c {
		w.block(&c[i])
	}
	w.tok(jsontext.EndArray)
}

// block writes the members b's type needs plus any other non-zero ones,
// so unmodeled combinations still round-trip.
func (w *writer) block(b *ContentBlock) {
	if len(b.Raw) > 0 {
		w.val(b.Raw)
		return
	}
	w.tok(jsontext.BeginObject)
	w.str("type", b.Type)
	if b.Text != "" || b.Type == BlockText {
		w.str("text", b.Text)
	}
	if s := b.Source; s != nil {
		w.name("source")
		w.tok(jsontext.BeginObject)
		w.str("type", s.Type)
		w.optStr("media_type", s.MediaType)
		w.optStr("data", s.Data)
		w.optStr("url", s.URL)
		w.extra(s.Extra)
		w.tok(jsontext.EndObject)
	}
	w.optStr("title", b.Title)
	w.optStr("context", b.Context)
	if b.Type == BlockThinking {
		// Both are required, even when display is omitted and text is empty.
		w.str("thinking", b.Thinking)
		w.str("signature", b.Signature)
	} else {
		w.optStr("thinking", b.Thinking)
		w.optStr("signature", b.Signature)
	}
	w.optStr("data", b.Data)
	w.optStr("id", b.ID)
	w.optStr("name", b.Name)
	if len(b.Input) > 0 || b.Type == BlockToolUse || b.Type == BlockServerToolUse {
		w.raw("input", b.Input, "{}")
	}
	w.optStr("tool_use_id", b.ToolUseID)
	if len(b.Content) > 0 {
		w.name("content")
		w.content(b.Content)
	}
	if b.IsError {
		w.name("is_error")
		w.tok(jsontext.True)
	}
	w.extra(b.Extra)
	w.cache(b.CacheControl)
	w.tok(jsontext.EndObject)
}

// MarshalJSONTo writes b with the same rules as request encoding.
func (b *ContentBlock) MarshalJSONTo(enc *jsontext.Encoder) error {
	w := &writer{e: enc}
	w.block(b)
	return w.err
}

// MarshalJSONTo writes c as an array.
func (c Content) MarshalJSONTo(enc *jsontext.Encoder) error {
	w := &writer{e: enc}
	w.content(c)
	return w.err
}

// setMember returns obj with member name set to val, keeping the other
// members and their order. Cold path: provider blocks and cache hints.
func setMember(obj jsontext.Value, name string, val jsontext.Value) (jsontext.Value, error) {
	d := jsontext.NewDecoder(bytes.NewReader(obj))
	var out bytes.Buffer
	w := &writer{e: jsontext.NewEncoder(&out)}
	if t, err := d.ReadToken(); err != nil || t.Kind() != '{' {
		return nil, errors.New("messages: not a JSON object")
	}
	w.tok(jsontext.BeginObject)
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
		w.raw(key, v, "null")
	}
	if !set {
		w.raw(name, val, "null")
	}
	w.tok(jsontext.EndObject)
	if w.err != nil {
		return nil, w.err
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n")), nil
}
