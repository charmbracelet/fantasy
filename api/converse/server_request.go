package converse

import (
	"encoding/json/jsontext"
	"slices"
	"strconv"
	"strings"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonr"
	"charm.land/fantasy/v2/internal/reqdec"
	"charm.land/fantasy/v2/internal/servercodec"
)

// Decoded is a decoded request. Whether its client wants a stream is not in
// the body: the path's method says so (converse or converse-stream).
type Decoded struct {
	Request *fantasy.Request
}

// Unmodeled returns the sorted names of the members kept raw in the request's
// *Options, nil when there are none: the top-level ones in its Extra, those
// this package does not model and those it does whose value it could not, and
// the model-specific ones inside additionalModelRequestFields. They are
// forwarded as the client sent them, and one replaces the modeled member of
// its name.
func (d *Decoded) Unmodeled() []string {
	o := d.options()
	if o == nil {
		return nil
	}
	names := append(servercodec.ExtraKeys(o.Extra), servercodec.ExtraKeys(o.AdditionalModelRequestFields)...)
	slices.Sort(names)
	return slices.Compact(names)
}

// DropUnmodeled deletes the members Unmodeled names, except those in allow,
// so that a client cannot reach past what the gateway checked or rewrote. A
// name in allow keeps a top-level member and one inside
// additionalModelRequestFields alike. Request fields stay, those decoded from
// additionalModelRequestFields (thinking, top_k) among them. What is nested
// in the request (ToolSpec.Extra) is not touched.
func (d *Decoded) DropUnmodeled(allow ...string) {
	if o := d.options(); o != nil {
		servercodec.DropExtra(&o.Extra, allow)
		servercodec.DropExtra(&o.AdditionalModelRequestFields, allow)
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

// DecodeRequest decodes a Converse request for model, the model of its URL
// path (/model/{model}/converse), which is where the API carries it. A
// modelId in the body is read only when model is empty and never overrides
// it. What DecodeRequest accepts re-encodes through NewRequest to a request
// of the same meaning.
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
// otherwise stays whole in *Options.Extra, where every unmodeled top-level
// member goes too (guardrailConfig, requestMetadata, ...); only a Converse
// client reads it.
//
// Last, NewRequest runs over the result, so what the converter cannot send
// is rejected with its own error, such as a forced tool choice with Claude
// thinking on.
func DecodeRequest(model string, body []byte) (*Decoded, error) {
	d := requestDecoder{req: &fantasy.Request{}, opts: &Options{}, model: model}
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
	// model is the request's model: the URL path's, else a body modelId.
	model string
	fam   family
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
}

func (d *requestDecoder) member(name []byte) error {
	// The name is converted before the value is read: name aliases the
	// decoder's buffer.
	n := string(name)
	d.At = n
	if d.Names.Seen(n) {
		// Merging would keep two messages arrays or join two system prompts.
		d.Err = d.RepeatedName(n, n)
		return d.Err
	}
	switch n {
	case "modelId":
		if d.model == "" {
			d.model = d.StrRequired()
		} else {
			d.Skip()
		}
	case "messages":
		if d.D.PeekKind() != '[' {
			d.Fail("messages", "messages must be an array")
			d.Skip()
			break
		}
		d.messages()
	case "system":
		if d.D.PeekKind() == 'n' {
			d.Skip() // null is an absent member
			break
		}
		d.system()
	case "inferenceConfig":
		if d.D.PeekKind() == 'n' {
			d.Skip()
			break
		}
		d.inferenceConfig()
	case "toolConfig":
		if d.D.PeekKind() == 'n' {
			d.Skip()
			break
		}
		d.toolConfig()
	case "additionalModelRequestFields":
		if v := d.Raw(); v.Kind() != 'n' {
			d.rawFields = v
		}
	case "outputConfig":
		if v := d.Raw(); v.Kind() != 'n' {
			d.outputConfig(v)
		}
	default:
		// guardrailConfig, requestMetadata, stream, serviceTier, ...: kept
		// whole, since a gateway that speaks Converse forwards them as they
		// are.
		d.ExtraMember([]byte(n), &d.opts.Extra)
	}
	if d.Err != nil {
		return d.Err // never a typed nil *fantasy.Error: that is a non-nil error
	}
	return nil
}

// rawAt reads the next value of the main decoder, reporting a malformed one
// at where with a snippet of the client's own bytes: the decoder's error
// names neither the block nor what the client sent.
func (d *requestDecoder) rawAt(where string) jsontext.Value {
	start := d.D.InputOffset()
	v, err := jsonr.Raw(d.D)
	if err != nil {
		d.At = where
		param := where + nestedPath(d.Src[start:])
		d.Fail(param, "invalid content block: "+reqdec.WireMessage(err, API)+" in "+d.Snippet(start))
		return nil
	}
	d.lastBlock, d.lastStart = where, start
	return v
}

// nestedMaxDepth bounds how deep nestedPath walks a malformed value: a
// client that sends unbounded nested containers must get an
// ErrInvalidRequest, not a stack overflow.
const nestedMaxDepth = 64

// nestedPath names the member and indexes of the container where b stops
// being valid JSON, e.g. ".toolResult.content[1]", or "" when it cannot be
// told or is nested deeper than nestedMaxDepth.
func nestedPath(b []byte) string {
	type frame struct {
		arr bool
		key string
		idx int
	}
	var frames []frame
	tooDeep := false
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
		if len(frames) >= nestedMaxDepth {
			tooDeep = true
			return false
		}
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
	if parse() || tooDeep {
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

func (d *requestDecoder) array(where string) bool {
	d.At = where
	if d.D.PeekKind() != '[' {
		d.Fail(where, where+" must be an array")
		d.Skip()
		return false
	}
	if _, err := d.D.ReadToken(); err != nil {
		d.ReadErr(err)
	}
	return d.Err == nil
}

// finish decodes the members that depended on later ones, marks reasoning as
// made by this API, and validates the request shape.
func (d *requestDecoder) finish() {
	switch {
	case d.model == "":
		d.Fail("modelId", "modelId is required: Converse carries it in the URL path, so a gateway calls DecodeRequest with the path's model")
	case strings.Contains(d.model, "#"):
		// fantasy marks reasoning blocks "api:model" and reads "#" there as
		// the start of an app's own tag.
		d.Fail("modelId", `modelId must not contain "#": it would make replayed reasoning look tagged`)
	}
	if d.Err != nil {
		return
	}
	d.req.Model = d.model
	d.fam = familyOf(d.model)
	if len(d.req.Messages) == 0 {
		d.Fail("messages", "messages must hold at least one message")
	}
	if d.rawFields != nil {
		d.fields(d.rawFields)
	}
	if d.rawToolChoice != nil {
		d.toolChoice(d.rawToolChoice)
	}
	if d.Err == nil && d.toolBlockAt != "" && d.tools == 0 {
		// The client would declare a stub tool for the history's calls.
		d.Fail(d.toolBlockAt, "a toolUse or toolResult block requires toolConfig.tools")
	}
	if d.Err == nil && d.statusAt != "" && !d.fam.takesToolStatus() {
		d.Fail(d.statusAt, "toolResult.status is documented for Claude and Nova models only; "+d.model+" would not be sent it")
	}
	d.samplers()
	if d.Err != nil {
		return
	}
	producer := fantasy.ProducerOf(API, d.model)
	for i := range d.req.Messages {
		for j := range d.req.Messages[i].Parts {
			markProducer(&d.req.Messages[i].Parts[j], producer)
		}
	}
	if len(d.opts.AdditionalModelRequestFields) > 0 || len(d.opts.Extra) > 0 {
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
