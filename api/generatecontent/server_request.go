package generatecontent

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

// DecodeRequest decodes a generateContent request body. The model is not
// in the body (it is in the URL path) and is left empty: a gateway sets
// Request.Model from the path before NewRequest, which decides the
// thinking budget and signature rules from it. Every other member is
// decoded without regard to the model: what depends on the model family
// is kept raw (see generationConfig), so what is accepted here re-encodes
// to the same body under any model, with one exception. A Gemini 3 model
// signs its function calls, and NewRequest applies the client's policy for
// one: when the current (last) turn carries no Gemini signature, its first
// function call is sent with the placeholder thoughtSignature
// (SkipSignature). For such a request the re-encoded body is the original
// one plus that member under a Gemini 3 model, and the original body under
// every other model.
//
// contents become one message per Content: role user, or model as
// assistant; NewRequest merges consecutive messages of one role back into
// one Content. A text part is a text part; consecutive ones stay separate
// parts. A thought part (thought: true) is a reasoning part made by this
// API, and one with a thoughtSignature is its own part, so the signature
// returns on it. A thoughtSignature on any other part of a model turn
// (text, function call, file) becomes a reasoning part holding only the
// signature, placed before the part; NewRequest puts it back on the part
// that follows. A function call is a tool call, its id kept, with args
// as the input; a function response is a tool result, its id the call id
// and its output or error text the result (an error key marks it failed).
// A part of a kind this package does not model (executableCode,
// codeExecutionResult, ...) is a provider part holding the part as it
// came, replayed verbatim.
//
// What fantasy cannot carry is refused with ErrInvalidRequest naming the
// member, never forwarded changed: a content with no role or another
// one, a content, or a message's worth of parts, that would map to
// nothing; a part with no known member; a thought or a signature in a
// user turn, or a signature on a function response (only model turns
// replay them); a text part with another member; a part holding text
// beside a data member, or an unmodeled member beside one (other than
// in a function response of a model turn, which is kept whole as it came);
// a function call without
// a name or with arguments that are not an object; a function response
// without a name, with a structured or non-string result ({"output":
// "text"} and {"error": "text"} are the shapes a tool result holds), or
// with other members; media without a media type, or inline data without
// data; a system instruction that is not text.
//
// systemInstruction becomes Request.System; its role (the API has none
// for it) is not kept. tools fill Request.Tools with their function
// declarations and Options.Tools with built-in tools, in wire order. A
// list that does not fit that shape (a built-in tool ahead of the
// function declarations, more than one tool holding declarations, a tool
// holding both, an empty list) stays whole in Extra["tools"], which wins
// over Request.Tools on encode. A declaration's parametersJsonSchema is
// the tool's schema; the older parameters (and generationConfig's
// responseSchema) are the same schema in the API's own spelling, and
// become JSON Schema: type names lowercased, nullable: true written as
// "null" among the types. Any other keyword passes as it is. A
// declaration without a schema, a call without args and an empty function
// response come back with the default the client writes for them.
//
// toolConfig.functionCallingConfig is typed for AUTO (the default, which
// sends nothing), NONE, ANY and ANY with one allowed name; another mode
// (VALIDATED), several names or other members keep toolConfig raw.
//
// generationConfig's temperature, topP, topK, maxOutputTokens,
// stopSequences, candidateCount (1 only) and responseJsonSchema with
// responseMimeType application/json are typed; thinkingConfig is typed
// where its meaning does not depend on the model family: thinkingBudget
// (at least -1), thinkingLevel, and includeThoughts alongside either. A
// thinkingConfig whose encoding would depend on the model (includeThoughts
// by itself, or with thinking turned off), a responseMimeType or schema
// the typed fields cannot carry (json without a schema, a schema without
// json, image output), a candidateCount above 1, or any other member
// keeps the whole generationConfig raw in Extra["generationConfig"], typed
// fields included. Out-of-range numbers and values of the wrong type are
// refused.
//
// Unknown top-level members (safetySettings, labels, ...) are kept in
// Request.Extra. A top-level member that appears twice is refused, and so
// is any kept raw value that repeats an object member name at any depth
// (a schema, call arguments, a provider part, an unknown member), since
// the encoder cannot write one back.
func DecodeRequest(body []byte) (*fantasy.Request, error) {
	d := requestDecoder{req: &fantasy.Request{}, opts: &Options{}}
	d.dec = jsontext.NewDecoder(bytes.NewReader(body), jsontext.AllowDuplicateNames(true))
	if d.dec.PeekKind() != '{' {
		return nil, invalid("", "request body must be a JSON object")
	}
	err := jsonr.Object(d.dec, &d.s, API, d.member)
	if d.err == nil {
		if err != nil {
			d.readErr(err)
		} else if _, err := d.dec.ReadToken(); !errors.Is(err, io.EOF) {
			d.fail("", "invalid JSON: trailing data after the request object")
		}
	}
	d.finish()
	if d.err != nil {
		return nil, d.err
	}
	if _, err := NewRequest(d.req, nil); err != nil {
		return nil, err
	}
	return d.req, nil
}

// requestDecoder reads the body with one jsontext decoder; at names the
// member being read, for errors. The first failure is kept in err.
type requestDecoder struct {
	dec   *jsontext.Decoder
	s     []byte
	at    string
	names nameSet // top-level member names seen
	req   *fantasy.Request
	opts  *Options
	err   *fantasy.Error
	// contents says a contents member was read.
	contents bool
	// raw members a gateway must get back whole: see DecodeRequest.
	rawTools, rawGeneration, rawToolConfig jsontext.Value
	toolsRaw, generationRaw, toolConfigRaw bool
	// builtinSeen marks a built-in tool among function tools; functionTools
	// counts the tools holding function declarations.
	builtinSeen   bool
	functionTools int
}

// decodedProducer is the Producer of reasoning and provider parts decoded
// from a request: this API, with no model, since the body names none.
const decodedProducer = API + ":"

func (d *requestDecoder) fail(param, msg string) {
	if d.err == nil {
		d.err = invalid(param, msg)
	}
}

// readErr maps a failed read of the member at to the request error.
func (d *requestDecoder) readErr(err error) {
	if err == nil || d.err != nil {
		return
	}
	msg := strings.TrimPrefix(strings.TrimPrefix(err.Error(), API+": "), "jsontext: ")
	if d.at == "" {
		msg = "invalid JSON: " + msg
	}
	d.fail(d.at, msg)
}

// finish applies the rules that depend on the whole body.
func (d *requestDecoder) finish() {
	if d.err != nil {
		return
	}
	if !d.contents {
		d.fail("contents", "contents is required")
		return
	}
	if d.toolsRaw {
		d.topExtra("tools", d.rawTools)
	}
	if d.generationRaw {
		d.topExtra("generationConfig", d.rawGeneration)
	}
	if d.toolConfigRaw {
		d.topExtra("toolConfig", d.rawToolConfig)
	}
	d.req.Options = []fantasy.Option{d.opts}
}

func (d *requestDecoder) member(name []byte) error {
	d.at = string(name) // name is invalid after the next read
	if d.names.seen(d.at) {
		// A repeated member would be silently answered by its last value.
		d.err = repeatedName(d.at, d.at)
		return d.err
	}
	switch d.at {
	case "contents":
		d.contents = true
		d.readContents(d.raw())
	case "systemInstruction":
		d.systemInstruction(d.raw())
	case "tools":
		d.rawTools = d.raw()
		d.readTools(d.rawTools)
	case "toolConfig":
		d.rawToolConfig = d.raw()
		d.readToolConfig(d.rawToolConfig)
	case "generationConfig":
		d.rawGeneration = d.raw()
		d.generationConfig(d.rawGeneration)
	case "cachedContent":
		d.opts.CachedContent = d.str()
	default:
		// A member with an empty name has no meaning to pass through, and
		// as an Extra key it would collide with itself on re-encode.
		if len(name) == 0 {
			d.fail("", "a member has an empty name")
			return d.dec.SkipValue()
		}
		d.unknown(d.at)
	}
	if d.err != nil {
		return d.err // never a typed nil *fantasy.Error: that is a non-nil error
	}
	return nil
}

// unknown keeps a member fantasy does not model, whole, unless it holds a
// repeated member name: the encoder cannot write one back out. A null
// carries nothing and is left out.
func (d *requestDecoder) unknown(key string) {
	v, err := jsonr.Raw(d.dec)
	if err != nil {
		d.readErr(err)
		return
	}
	if v.Kind() == 'n' {
		return
	}
	d.topExtra(key, v)
}

func (d *requestDecoder) topExtra(key string, v jsontext.Value) {
	if d.err != nil {
		return
	}
	if jsonr.HasDuplicateNames(v) {
		d.err = repeatedNames(key)
		return
	}
	if d.req.Extra == nil {
		d.req.Extra = make(map[string]jsontext.Value)
	}
	d.req.Extra[key] = v
}

// str reads a string member; null reads as absent and any other type fails.
func (d *requestDecoder) str() string {
	s, err := jsonr.String(d.dec, &d.s, API)
	d.readErr(err)
	return s
}

// raw reads any member as a copy that outlives the next read.
func (d *requestDecoder) raw() jsontext.Value {
	v, err := jsonr.Raw(d.dec)
	d.readErr(err)
	return v
}

// boolean reads a boolean or null; ok is false for any other value.
func (d *requestDecoder) boolean(where string) (b, ok bool) {
	v := d.raw()
	switch v.Kind() {
	case 'n':
		return false, true
	case 't':
		return true, true
	case 'f':
		return false, true
	}
	if d.err == nil {
		d.fail(where, where+" must be a boolean or null")
	}
	return false, false
}

// integer reads an integer or null; a fraction is not one.
func (d *requestDecoder) integer(where string) (n int64, ok bool) {
	t, err := d.dec.ReadToken()
	d.readErr(err)
	if err != nil || t.Kind() == 'n' {
		return 0, false
	}
	if t.Kind() != '0' {
		d.fail(where, where+" must be an integer or null")
		return 0, false
	}
	n, err = t.Int()
	if err != nil {
		d.fail(where, where+" must be an integer or null")
		return 0, false
	}
	return n, true
}

// number reads a number or null.
func (d *requestDecoder) number(where string) (f float64, ok bool) {
	t, err := d.dec.ReadToken()
	d.readErr(err)
	if err != nil || t.Kind() == 'n' {
		return 0, false
	}
	if t.Kind() != '0' {
		d.fail(where, where+" must be a number or null")
		return 0, false
	}
	f, err = t.Float()
	if err != nil {
		d.fail(where, where+" must be a number or null")
		return 0, false
	}
	return f, true
}

// list calls f with each element of the array v, named by its index.
func (d *requestDecoder) list(where string, v jsontext.Value, f func(where string, v jsontext.Value)) {
	if v.Kind() != '[' {
		d.fail(where, where+" must be an array")
		return
	}
	outer, at := d.dec, d.at
	d.dec, d.at = subDecoder(v), where
	d.dec.ReadToken() // the array's bracket
	for i := 0; d.dec.PeekKind() != ']'; i++ {
		e, err := jsonr.Raw(d.dec)
		if err != nil {
			d.readErr(err)
			break
		}
		f(where+"["+strconv.Itoa(i)+"]", e)
		if d.err != nil {
			break
		}
	}
	d.dec, d.at = outer, at
}

// with hands each member of the object v to f, which reads the value from
// d.dec. The walk stops at the first failure.
func (d *requestDecoder) with(where string, v jsontext.Value, f func(name string)) {
	outer, at := d.dec, d.at
	d.at = where
	if v.Kind() != '{' {
		d.fail(where, where+" must be an object")
		d.dec, d.at = outer, at
		return
	}
	d.dec = subDecoder(v)
	var names nameSet
	err := jsonr.Object(d.dec, &d.s, API, func(name []byte) error {
		key := string(name) // name is invalid after the next read
		if names.seen(key) {
			d.err = repeatedName(where, key)
			return errStop
		}
		d.at = where + "." + key
		f(key)
		if d.err != nil {
			return errStop
		}
		return nil
	})
	d.dec, d.at = outer, at
	if !errors.Is(err, errStop) {
		d.readErr(err)
	}
}

var errStop = errors.New("generatecontent: stop reading this object")

// nameSet remembers the member names seen so far in one object. The usual
// object has fewer than eight members, so a fixed array avoids a map
// allocation and only overflow falls back to one.
type nameSet struct {
	small [8]string
	n     int
	big   map[string]struct{}
}

// seen records name and reports whether it was already there.
func (s *nameSet) seen(name string) bool {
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

// repeatedName is the error for a member name that appears twice.
func repeatedName(param, name string) *fantasy.Error {
	return invalid(param, "member "+name+" appears twice")
}

// repeatedNames is the error for a kept value that repeats an object
// member name: the encoder writes such a value verbatim, and the API's
// JSON (like the default decoder) reads one name only.
func repeatedNames(param string) *fantasy.Error {
	return invalid(param, "a value repeats an object member name, which cannot be passed through")
}

func subDecoder(v jsontext.Value) *jsontext.Decoder {
	return jsontext.NewDecoder(bytes.NewReader(v), jsontext.AllowDuplicateNames(true))
}

// unquote is the string value v, "" for any other value.
func unquote(v jsontext.Value) string {
	if v.Kind() != '"' {
		return ""
	}
	b, _ := jsontext.AppendUnquote(nil, v)
	return string(b)
}
