package converse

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

// DecodeRequest decodes a Converse request whose body carries its modelId.
// Converse itself carries the model in the URL path, not in the body, so a
// gateway that reads it there calls DecodeRequestFor; see it for the rules.
func DecodeRequest(body []byte) (*fantasy.Request, error) {
	return DecodeRequestFor("", body)
}

// DecodeRequestFor decodes a Converse request for the model of its URL path
// (model, which a body modelId names when model is empty). What it accepts
// re-encodes through NewRequest to a request of the same meaning.
//
// messages map to fantasy roles: a toolResult block to a tool result part in
// the user message carrying it, toolUse to a tool call, reasoningContent to
// reasoning with its signature or redacted bytes, which replays to this API,
// and an image or document to a file whose media type is the block's format.
// system is hoisted to Request.System, and a cachePoint becomes a cache
// hint on the block it follows. A member fantasy cannot carry is rejected
// with ErrInvalidRequest naming it, never dropped or forwarded changed: an
// unknown member anywhere, a block with a member of another block's type, a
// member naming nothing a request needs being the only exception (see
// below). A top-level member that appears twice is rejected, not merged, and
// so is a kept raw value that repeats an object member name, since the
// encoder refuses to write one.
//
// Blocks that cannot be carried at all are rejected: a block type this
// package does not model (video, guardContent), unsigned reasoning, which
// the model does not accept back, a toolUse whose input is not an object, a
// document with a text source (the client sends bytes), a document whose
// name the client would rewrite, an S3 location with a bucketOwner, a
// toolResult with no content, and a tool block where the API refuses one (a
// file in an assistant message, a toolResult in an assistant message, a
// toolUse in a user message). A toolUse or toolResult block without
// toolConfig.tools is rejected too, since the client would declare a stub
// tool for it.
//
// What carries nothing is left out, as the client sends it: an empty text
// block, a toolResult.status of "success" (the default), toolChoice auto
// (the default, which Converse clients leave out), empty objects and arrays
// (an inferenceConfig, a system or an additionalModelRequestFields that
// holds nothing), and a null wherever a member is optional.
//
// The model's family decides the model-specific members, as in the client:
// toolResult.status "error" and toolChoice any are rejected for a family
// that does not document them, since the client drops them there.
// additionalModelRequestFields are decoded where the client derives them:
// thinking for Claude, reasoningConfig for Nova 2 and reasoning_effort for
// gpt-oss set Request.Reasoning, and top_k (topK for Nova) sets TopK; every
// other member travels in *Options.AdditionalModelRequestFields. Claude
// with thinking on takes no sampler, as the API rejects it, and thinking
// needs an inferenceConfig.maxTokens above its budget, since the client
// would invent one. outputConfig is a JSON schema output when it says so and
// otherwise stays whole in Request.Extra, where every unmodeled top-level
// member goes too (guardrailConfig, requestMetadata, ...).
//
// Last, NewRequest runs over the result, so what the converter cannot send
// is rejected with its own error, such as a forced tool choice with Claude
// thinking on.
func DecodeRequestFor(model string, body []byte) (*fantasy.Request, error) {
	d := requestDecoder{src: body, req: &fantasy.Request{}, opts: &Options{}, pathModel: model}
	d.d = jsontext.NewDecoder(bytes.NewReader(body), jsontext.AllowDuplicateNames(true))
	if d.d.PeekKind() != '{' {
		return nil, invalid("", "request body must be a JSON object")
	}
	if err := jsonr.Object(d.d, &d.s, API, d.member); err != nil && d.err == nil {
		d.readErr(err)
	}
	if d.err == nil {
		if _, err := d.d.ReadToken(); !errors.Is(err, io.EOF) {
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
	// src is the client's body, for error snippets.
	src  []byte
	d    *jsontext.Decoder
	s    []byte
	at   string
	req  *fantasy.Request
	opts *Options
	// model is the request's model: a body modelId, else pathModel, the
	// model of the URL path a gateway decoded.
	model     string
	pathModel string
	fam       family
	err       *fantasy.Error
	// members that depend on ones that may follow them are kept raw and
	// decoded in finish: toolChoice needs the tools, additionalModel
	// request fields need the model's family.
	rawToolChoice jsontext.Value
	rawFields     jsontext.Value
	// tools counts the toolSpec tools; toolBlocks is set by a toolUse or
	// toolResult block. A toolChoice needs the former, and a tool block
	// needs one of the two.
	tools      int
	toolBlocks bool
	// hasMaxTokens tells an absent maxTokens from a zero one.
	hasMaxTokens bool
	// statusAt is the first toolResult carrying status "error", which
	// only some model families document; toolBlockAt the first toolUse or
	// toolResult block, which needs toolConfig.tools. Both are checked in
	// finish, where the model and the tools are known.
	statusAt    string
	toolBlockAt string
	// lastBlock is the last content block location read, and lastStart its
	// offset in src, for reporting a message truncated after it.
	lastBlock string
	lastStart int64
	// names holds the top-level member names read so far: a repeated name
	// is rejected rather than merged.
	names nameSet
}

// nameSet remembers the names seen so far. A request has fewer than eight
// members on the usual path, so a fixed array avoids a map allocation and
// only overflow falls back to one.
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
	msg := wireMessage(err)
	if d.at == "" {
		msg = "invalid JSON: " + msg
	}
	d.fail(d.at, msg)
}

// wireMessage is err without the package prefixes the wire decoder adds.
func wireMessage(err error) string {
	return strings.TrimPrefix(strings.TrimPrefix(err.Error(), API+": "), "jsontext: ")
}

func (d *requestDecoder) member(name []byte) error {
	// The name is converted before the value is read: name aliases the
	// decoder's buffer.
	n := string(name)
	d.at = n
	if d.names.seen(n) {
		// Merging would keep two messages arrays or join two system prompts.
		d.err = invalid(n, "member "+n+" appears twice")
		return d.err
	}
	switch n {
	case "modelId":
		if d.model == "" {
			d.model = d.str()
		} else {
			d.skip()
		}
	case "messages":
		if d.d.PeekKind() != '[' {
			d.fail("messages", "messages must be an array")
			d.skip()
			break
		}
		d.messages()
	case "system":
		if d.d.PeekKind() == 'n' {
			d.skip() // null is an absent member
			break
		}
		d.system()
	case "inferenceConfig":
		if d.d.PeekKind() == 'n' {
			d.skip()
			break
		}
		d.inferenceConfig()
	case "toolConfig":
		if d.d.PeekKind() == 'n' {
			d.skip()
			break
		}
		d.toolConfig()
	case "additionalModelRequestFields":
		if v := d.raw(); v.Kind() != 'n' {
			d.rawFields = v
		}
	case "outputConfig":
		if v := d.raw(); v.Kind() != 'n' {
			d.outputConfig(v)
		}
	default:
		// guardrailConfig, requestMetadata, stream, serviceTier, ...: kept
		// whole, since a gateway that speaks Converse forwards them as they
		// are.
		v := d.raw()
		if d.err == nil {
			d.topExtra(n, v)
		}
	}
	if d.err != nil {
		return d.err // never a typed nil *fantasy.Error: that is a non-nil error
	}
	return nil
}

// topExtra keeps a top-level member whole in Request.Extra, unless it holds
// an object that repeats a member name, which the encoder refuses to write.
func (d *requestDecoder) topExtra(name string, v jsontext.Value) {
	if jsonr.HasDuplicateNames(v) {
		d.fail(name, "a value of "+name+" repeats an object member name, which cannot be passed through")
		return
	}
	jsonr.ExtraValueKey(&d.req.Extra, name, v)
}

// str reads a string member; null and any other type fail.
func (d *requestDecoder) str() string {
	if d.d.PeekKind() != '"' {
		d.fail(d.at, d.at+" must be a string")
		d.skip()
		return ""
	}
	s, err := jsonr.String(d.d, &d.s, API)
	d.readErr(err)
	return s
}

// raw reads any member as a copy that outlives the next read.
func (d *requestDecoder) raw() jsontext.Value {
	v, err := jsonr.Raw(d.d)
	d.readErr(err)
	return v
}

// rawAt reads the next value of the main decoder, reporting a malformed one
// at where with a snippet of the client's own bytes: the decoder's error
// names neither the block nor what the client sent.
func (d *requestDecoder) rawAt(where string) jsontext.Value {
	start := d.d.InputOffset()
	v, err := jsonr.Raw(d.d)
	if err != nil {
		d.at = where
		param := where + nestedPath(d.src[start:])
		d.fail(param, "invalid content block: "+wireMessage(err)+" in "+d.snippet(start))
		return nil
	}
	d.lastBlock, d.lastStart = where, start
	return v
}

// nestedPath names the member and indexes of the container where b stops
// being valid JSON, e.g. ".toolResult.content[1]", or "" when it cannot be
// told.
func nestedPath(b []byte) string {
	type frame struct {
		arr bool
		key string
		idx int
	}
	var frames []frame
	var parse func() bool
	i := 0
	skip := func() {
		for i < len(b) && (b[i] == ' ' || b[i] == '\t' || b[i] == '\n' || b[i] == '\r') {
			i++
		}
	}
	readString := func() (string, bool) {
		if i >= len(b) || b[i] != '"' {
			return "", false
		}
		i++
		start := i
		var buf []byte
		for i < len(b) {
			c := b[i]
			if c == '\\' {
				i += 2
				continue
			}
			if c == '"' {
				s := string(b[start:i])
				if buf != nil {
					s = string(buf) + s
				}
				i++
				return s, true
			}
			i++
		}
		return "", false
	}
	isDelim := func(c byte) bool {
		return c == ',' || c == ']' || c == '}' || c == ' ' || c == '\t' || c == '\n' || c == '\r'
	}
	parse = func() bool {
		skip()
		if i >= len(b) {
			return false
		}
		switch b[i] {
		case '{':
			i++
			frames = append(frames, frame{})
			skip()
			if i < len(b) && b[i] == '}' {
				i++
				frames = frames[:len(frames)-1]
				return true
			}
			for {
				skip()
				key, ok := readString()
				if !ok {
					return false
				}
				frames[len(frames)-1].key = key
				skip()
				if i >= len(b) || b[i] != ':' {
					return false
				}
				i++
				if !parse() {
					return false
				}
				skip()
				if i < len(b) && b[i] == ',' {
					i++
					continue
				}
				if i < len(b) && b[i] == '}' {
					i++
					frames = frames[:len(frames)-1]
					return true
				}
				return false
			}
		case '[':
			i++
			frames = append(frames, frame{arr: true})
			skip()
			if i < len(b) && b[i] == ']' {
				i++
				frames = frames[:len(frames)-1]
				return true
			}
			for {
				if !parse() {
					return false
				}
				frames[len(frames)-1].idx++
				skip()
				if i < len(b) && b[i] == ',' {
					i++
					continue
				}
				if i < len(b) && b[i] == ']' {
					i++
					frames = frames[:len(frames)-1]
					return true
				}
				return false
			}
		case '"':
			_, ok := readString()
			return ok
		default:
			start := i
			for i < len(b) && !isDelim(b[i]) {
				i++
			}
			return i > start
		}
	}
	if parse() {
		return ""
	}
	var out []byte
	for _, f := range frames {
		if f.arr {
			out = append(out, '[')
			out = append(out, strconv.Itoa(f.idx)...)
			out = append(out, ']')
		} else if f.key != "" {
			out = append(out, '.')
			out = append(out, f.key...)
		}
	}
	return string(out)
}

// snippet is the beginning of what d read from offset start, cut short.
func (d *requestDecoder) snippet(start int64) string {
	end := min(d.d.InputOffset(), int64(len(d.src)))
	if start < 0 || start >= end {
		return "…"
	}
	s := bytes.TrimLeft(d.src[start:min(end, start+snippetLen)], ", \t\r\n")
	if end-start > snippetLen {
		return string(s) + "…"
	}
	return string(s)
}

// snippetLen is the most bytes of a refused block an error quotes.
const snippetLen = 60

// number reads a number or null.
func (d *requestDecoder) number() *float64 {
	t, err := d.d.ReadToken()
	if err != nil {
		d.readErr(err)
		return nil
	}
	if t.Kind() == 'n' {
		return nil
	}
	if t.Kind() != '0' {
		d.fail(d.at, d.at+" must be a number or null")
		return nil
	}
	f, err := t.Float()
	if err != nil {
		d.fail(d.at, d.at+" must be a number or null")
		return nil
	}
	return &f
}

// integer reads an integer member (null is 0); ok is false for any other
// value.
func (d *requestDecoder) integer() (int64, bool) {
	v, err := jsonr.Int(d.d, API)
	if err != nil {
		d.readErr(err)
		return 0, false
	}
	return v, true
}

// skip steps over the value of a failed member.
func (d *requestDecoder) skip() {
	if d.d.PeekKind() != 0 {
		d.readErr(d.d.SkipValue())
	}
}

// text is the string value v; any other value fails at where.
func (d *requestDecoder) text(where string, v jsontext.Value) string {
	d.at = where
	if v.Kind() != '"' {
		d.fail(where, where+" must be a string")
		return ""
	}
	b, err := jsontext.AppendUnquote(nil, v)
	d.readErr(err)
	return string(b)
}

// array opens the array member at where; reports whether it is one.
func (d *requestDecoder) array(where string) bool {
	d.at = where
	if d.d.PeekKind() != '[' {
		d.fail(where, where+" must be an array")
		d.skip()
		return false
	}
	if _, err := d.d.ReadToken(); err != nil {
		d.readErr(err)
	}
	return d.err == nil
}

// with hands each member of the object v to f, which reads the value from
// d.d. The walk stops at the first failure.
func (d *requestDecoder) with(where string, v jsontext.Value, f func(name string)) {
	d.at = where
	if v.Kind() != '{' {
		d.fail(where, where+" must be an object")
		return
	}
	outer := d.d
	d.d = jsontext.NewDecoder(bytes.NewReader(v), jsontext.AllowDuplicateNames(true))
	var names nameSet
	err := jsonr.Object(d.d, &d.s, API, func(name []byte) error {
		d.at = where + "." + string(name)
		if names.seen(string(name)) {
			// The last of two members would silently win on the way back.
			d.err = invalid(d.at, "member "+string(name)+" appears twice")
			return d.err
		}
		f(string(name))
		if d.err != nil {
			return errStop
		}
		return nil
	})
	d.d, d.at = outer, where
	if !errors.Is(err, errStop) {
		d.readErr(err)
	}
}

var errStop = errors.New("stop reading this object")

// rawOK reports whether a raw value the decoder keeps can be written back:
// one that repeats an object member name cannot, since the encoder refuses.
func (d *requestDecoder) rawOK(where string, v jsontext.Value) bool {
	if jsonr.HasDuplicateNames(v) {
		d.fail(where, "a value repeats an object member name, which cannot be passed through")
		return false
	}
	return true
}

// finish decodes the members that depended on later ones, marks reasoning as
// made by this API, and validates the request shape.
func (d *requestDecoder) finish() {
	if d.model == "" {
		d.model = d.pathModel
	}
	switch {
	case d.model == "":
		d.fail("modelId", "modelId is required: Converse carries it in the URL path, so a gateway calls DecodeRequestFor with the path's model")
	case strings.Contains(d.model, "#"):
		// fantasy marks reasoning blocks "api:model" and reads "#" there as
		// the start of an app's own tag.
		d.fail("modelId", `modelId must not contain "#": it would make replayed reasoning look tagged`)
	}
	if d.err != nil {
		return
	}
	d.req.Model = d.model
	d.fam = familyOf(d.model)
	if len(d.req.Messages) == 0 {
		d.fail("messages", "messages must hold at least one message")
	}
	if d.rawFields != nil {
		d.fields(d.rawFields)
	}
	if d.rawToolChoice != nil {
		d.toolChoice(d.rawToolChoice)
	}
	if d.err == nil && d.toolBlockAt != "" && d.tools == 0 {
		// The client would declare a stub tool for the history's calls.
		d.fail(d.toolBlockAt, "a toolUse or toolResult block requires toolConfig.tools")
	}
	if d.err == nil && d.statusAt != "" && !d.fam.takesToolStatus() {
		d.fail(d.statusAt, "toolResult.status is documented for Claude and Nova models only; "+d.model+" would not be sent it")
	}
	d.samplers()
	if d.err != nil {
		return
	}
	producer := fantasy.ProducerOf(API, d.model)
	for i := range d.req.Messages {
		for j := range d.req.Messages[i].Parts {
			markProducer(&d.req.Messages[i].Parts[j], producer)
		}
	}
	if len(d.opts.AdditionalModelRequestFields) > 0 {
		d.req.Options = []fantasy.Option{d.opts}
	}
}

// markProducer records the API and model that made the reasoning in p and
// its tool results, so each replays to the request's own model.
func markProducer(p *fantasy.Part, producer string) {
	if p.Reasoning != nil && p.Reasoning.Producer == "" {
		p.Reasoning.Producer = producer
	}
	if p.ToolResult != nil {
		for i := range p.ToolResult.Parts {
			markProducer(&p.ToolResult.Parts[i], producer)
		}
	}
}

// index numbers a member of an array for errors.
func index(where string, i int) string { return where + "[" + strconv.Itoa(i) + "]" }
