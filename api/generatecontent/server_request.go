package generatecontent

import (
	"encoding/json/jsontext"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonr"
	"charm.land/fantasy/v2/internal/reqdec"
	"charm.land/fantasy/v2/internal/servercodec"
)

// Decoded is a decoded request. Whether its client wants a stream is not in
// the body: the path's method says so (generateContent or
// streamGenerateContent), and its alt=sse query the framing
// (EncodeOptions.JSONArray without it).
type Decoded struct {
	Request *fantasy.Request
}

// Unmodeled returns the sorted names of the top-level members kept raw in
// the Extra of the request's *Options, nil when there are none: those this
// package does not model, and those it does whose value it could not. They
// are forwarded as the client sent them, and one replaces the modeled member
// of its name.
func (d *Decoded) Unmodeled() []string {
	if o := d.options(); o != nil {
		return servercodec.ExtraKeys(o.Extra)
	}
	return nil
}

// DropUnmodeled deletes the members Unmodeled names, except those in allow,
// so that a client cannot reach past what the gateway checked or rewrote.
// Typed Options and Request fields stay, and built-in tools (googleSearch,
// ...) are among them: they are in Options.Tools unless the list had to be
// kept raw, so a gateway that forbids them clears that too. Dropping a raw
// "generationConfig" leaves the settings of it that Request holds. What is
// nested in the request (ToolSpec.Extra, provider parts) is not touched.
func (d *Decoded) DropUnmodeled(allow ...string) {
	if o := d.options(); o != nil {
		servercodec.DropExtra(&o.Extra, allow)
	}
}

// SetModel renames the request to model, the upstream's name for what the
// client asked for. Use it rather than setting Request.Model: reasoning and
// provider blocks in the history replay only to the model that made them, so
// it marks those of the client's model as made by the new one too.
func (d *Decoded) SetModel(model string) {
	if d != nil {
		servercodec.SetModel(d.Request, API, model)
	}
}

// options is the request's own *Options, nil when it has none.
func (d *Decoded) options() *Options {
	if d == nil || d.Request == nil {
		return nil
	}
	o, _ := fantasy.OptionFor[*Options](d.Request)
	return o
}

// DecodeRequest decodes a generateContent request for model, which the API
// carries in the URL path (/v1beta/models/{model}:generateContent) and not
// in the body. A model the client could not put back in a path is refused
// with ErrInvalidRequest naming model. Every member of the body is decoded
// without regard to the model: what depends on the model family is kept raw
// (see generationConfig), so what is accepted here re-encodes to the same
// body under any model, with two exceptions. Function calls and responses
// without an id come back with the one they are given below. A Gemini 3 model signs its
// function calls, and NewRequest applies the client's policy for one: when
// the current (last) turn carries no Gemini signature, its first function
// call is sent with the placeholder thoughtSignature (SkipSignature). For
// such a request the re-encoded body is the original one plus that member
// under a Gemini 3 model, and the original body under every other model.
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
// The API lets both leave the id out: such a call gets call_1, call_2, ...,
// and such a response the id of the first unanswered call of its name. The
// client sends those ids too, which the API takes, pairing the same way.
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
// Unknown top-level members (safetySettings, labels, ...) are kept in the
// Extra of the request's *Options, which only a generateContent client
// reads. A top-level member that appears twice is refused, and so is any
// kept raw value that repeats an object member name at any depth (a schema,
// call arguments, a provider part, an unknown member), since the encoder
// cannot write one back.
func DecodeRequest(model string, body []byte) (*Decoded, error) {
	if err := checkModel(model); err != nil {
		return nil, err
	}
	d := requestDecoder{req: &fantasy.Request{Model: model}, opts: &Options{}, producer: fantasy.ProducerOf(API, model)}
	if !d.Open(body, API) {
		return nil, invalid("", "request body must be a JSON object")
	}
	if err := jsonr.Object(d.D, &d.S, API, d.member); err != nil {
		d.ReadErr(err)
	}
	d.End()
	d.finish()
	if d.Err != nil {
		return nil, d.Err
	}
	if _, err := NewRequest(d.req, nil); err != nil {
		return nil, err
	}
	return &Decoded{Request: d.req}, nil
}

// requestDecoder reads the body with the shared request-decoder kit.
type requestDecoder struct {
	reqdec.Decoder
	req  *fantasy.Request
	opts *Options
	// producer marks the reasoning and provider parts decoded as made by
	// this API and the request's model.
	producer string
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

// finish applies the rules that depend on the whole body.
func (d *requestDecoder) finish() {
	if d.Err != nil {
		return
	}
	if !d.contents {
		d.Fail("contents", "contents is required")
		return
	}
	if d.toolsRaw {
		d.Extra("tools", d.rawTools, &d.opts.Extra)
	}
	if d.generationRaw {
		d.Extra("generationConfig", d.rawGeneration, &d.opts.Extra)
	}
	if d.toolConfigRaw {
		d.Extra("toolConfig", d.rawToolConfig, &d.opts.Extra)
	}
	d.req.Options = []fantasy.Option{d.opts}
}

func (d *requestDecoder) member(name []byte) error {
	d.At = string(name) // name is invalid after the next read
	if d.Names.Seen(d.At) {
		// A repeated member would be silently answered by its last value.
		d.Err = d.RepeatedName(d.At, d.At)
		return d.Err
	}
	switch d.At {
	case "contents":
		d.contents = true
		d.readContents(d.Raw())
	case "systemInstruction":
		d.systemInstruction(d.Raw())
	case "tools":
		d.rawTools = d.Raw()
		d.readTools(d.rawTools)
	case "toolConfig":
		d.rawToolConfig = d.Raw()
		d.readToolConfig(d.rawToolConfig)
	case "generationConfig":
		d.rawGeneration = d.Raw()
		d.generationConfig(d.rawGeneration)
	case "cachedContent":
		d.opts.CachedContent = d.Str()
	default:
		// A member with an empty name has no meaning to pass through, and
		// as an Extra key it would collide with itself on re-encode.
		if len(name) == 0 {
			d.Fail("", "a member has an empty name")
			return d.D.SkipValue()
		}
		d.unknown(d.At)
	}
	if d.Err != nil {
		return d.Err // never a typed nil *fantasy.Error: that is a non-nil error
	}
	return nil
}

// unknown keeps a member fantasy does not model, whole, unless it holds a
// repeated member name: the encoder cannot write one back out. A null
// carries nothing and is left out.
func (d *requestDecoder) unknown(key string) {
	if v := d.Raw(); v.Kind() != 'n' {
		d.Extra(key, v, &d.opts.Extra)
	}
}
