package chatcompletions

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"strconv"
	"unicode/utf8"
)

// ChunkDecoder decodes stream chunks without reflection, reusing its
// buffers and the destination Chunk across calls. Strings that repeat from
// one chunk to the next (id, model, role) are not reallocated.
type ChunkDecoder struct {
	// KeepExtra collects unknown members into the Extra maps. It costs
	// allocations per chunk, so it is off on the hot path.
	KeepExtra bool

	dec     *jsontext.Decoder
	own     jsontext.Decoder
	buf     bytes.Buffer
	scratch []byte
	ints    []int
	usage   Usage
	errBody ErrorBody
}

var errNotObject = errors.New("chatcompletions: chunk is not a JSON object")

// Decode parses data into c. Slices and pointers in c may alias the
// decoder's memory and stay valid only until the next Decode.
func (d *ChunkDecoder) Decode(data []byte, c *Chunk) error {
	d.buf = *bytes.NewBuffer(data)
	// Servers repeat keys and send invalid UTF-8 often enough; accept both.
	d.own.Reset(&d.buf, jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	d.dec = &d.own
	d.ints = d.ints[:0]
	return d.chunk(c)
}

// UnmarshalJSONFrom decodes c with the hand-written walker, keeping
// unknown members in Extra.
func (c *Chunk) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	d := ChunkDecoder{KeepExtra: true, dec: dec}
	*c = Chunk{}
	return d.chunk(c)
}

func (d *ChunkDecoder) chunk(c *Chunk) error {
	ok, err := d.open('{')
	if err != nil {
		return err
	}
	if !ok {
		return errNotObject
	}
	prevID, prevObj, prevModel, prevFP := c.ID, c.Object, c.Model, c.SystemFingerprint
	c.ID, c.Object, c.Model, c.SystemFingerprint, c.Created = "", "", "", "", 0
	c.Usage, c.Error = nil, nil
	clear(c.Extra)
	choices := c.Choices[:0]
	for d.dec.PeekKind() != '}' {
		k, err := d.name()
		if err != nil {
			return err
		}
		switch string(k) {
		case "id":
			c.ID, err = d.str(prevID)
		case "object":
			c.Object, err = d.str(prevObj)
		case "model":
			c.Model, err = d.str(prevModel)
		case "system_fingerprint":
			c.SystemFingerprint, err = d.str(prevFP)
		case "created":
			c.Created, err = d.int()
		case "choices":
			choices, err = d.choices(choices)
		case "usage":
			c.Usage, err = d.usageValue()
		case "error":
			var ok bool
			d.errBody, ok, err = d.errorBody()
			if ok {
				c.Error = &d.errBody
			}
		default:
			err = d.extra(&c.Extra, k)
		}
		if err != nil {
			return err
		}
	}
	c.Choices = choices
	_, err = d.dec.ReadToken()
	return err
}

func (d *ChunkDecoder) choices(choices []Choice) ([]Choice, error) {
	ok, err := d.open('[')
	if !ok || err != nil {
		return choices, err
	}
	for d.dec.PeekKind() != ']' {
		n := len(choices)
		if n < cap(choices) {
			choices = choices[:n+1]
		} else {
			choices = append(choices, Choice{})
		}
		if err := d.choice(&choices[n]); err != nil {
			return choices, err
		}
	}
	_, err = d.dec.ReadToken()
	return choices, err
}

func (d *ChunkDecoder) choice(ch *Choice) error {
	prevFinish, prevRole := ch.FinishReason, ch.Delta.Role
	ch.Index, ch.FinishReason = 0, ""
	clear(ch.Extra)
	ch.Delta = Delta{ToolCalls: ch.Delta.ToolCalls[:0], Extra: ch.Delta.Extra}
	clear(ch.Delta.Extra)
	ok, err := d.open('{')
	if !ok || err != nil {
		return err
	}
	for d.dec.PeekKind() != '}' {
		k, err := d.name()
		if err != nil {
			return err
		}
		switch string(k) {
		case "index":
			var n int64
			n, err = d.int()
			ch.Index = int(n)
		case "delta":
			err = d.delta(&ch.Delta, prevRole)
		case "finish_reason":
			ch.FinishReason, err = d.str(prevFinish)
		default:
			err = d.extra(&ch.Extra, k)
		}
		if err != nil {
			return err
		}
	}
	_, err = d.dec.ReadToken()
	return err
}

func (d *ChunkDecoder) delta(dl *Delta, prevRole string) error {
	ok, err := d.open('{')
	if !ok || err != nil {
		return err
	}
	for d.dec.PeekKind() != '}' {
		k, err := d.name()
		if err != nil {
			return err
		}
		switch string(k) {
		case "role":
			dl.Role, err = d.str(prevRole)
		case "content":
			dl.Content, err = d.text()
		case "reasoning_content":
			dl.ReasoningContent, err = d.str("")
		case "reasoning":
			dl.Reasoning, err = d.str("")
		case "reasoning_text":
			dl.ReasoningText, err = d.str("")
		case "refusal":
			dl.Refusal, err = d.str("")
		case "tool_calls":
			dl.ToolCalls, err = d.toolCalls(dl.ToolCalls)
		default:
			err = d.extra(&dl.Extra, k)
		}
		if err != nil {
			return err
		}
	}
	_, err = d.dec.ReadToken()
	return err
}

// text reads string content, or joins the text parts of array content
// (Mistral streams content as parts).
func (d *ChunkDecoder) text() (string, error) {
	if d.dec.PeekKind() != '[' {
		return d.str("")
	}
	if _, err := d.dec.ReadToken(); err != nil {
		return "", err
	}
	var out []byte
	for d.dec.PeekKind() != ']' {
		ok, err := d.open('{')
		if err != nil {
			return "", err
		}
		if !ok {
			continue
		}
		var typ, txt string
		for d.dec.PeekKind() != '}' {
			k, err := d.name()
			if err != nil {
				return "", err
			}
			switch string(k) {
			case "type":
				typ, err = d.str("")
			case "text":
				txt, err = d.str("")
			default:
				err = d.dec.SkipValue()
			}
			if err != nil {
				return "", err
			}
		}
		if _, err := d.dec.ReadToken(); err != nil {
			return "", err
		}
		if typ == "" || typ == PartText {
			out = append(out, txt...)
		}
	}
	_, err := d.dec.ReadToken()
	return string(out), err
}

func (d *ChunkDecoder) toolCalls(calls []ToolCall) ([]ToolCall, error) {
	ok, err := d.open('[')
	if !ok || err != nil {
		return calls, err
	}
	for d.dec.PeekKind() != ']' {
		n := len(calls)
		if n < cap(calls) {
			calls = calls[:n+1]
		} else {
			calls = append(calls, ToolCall{})
		}
		if err := d.toolCall(&calls[n]); err != nil {
			return calls, err
		}
	}
	_, err = d.dec.ReadToken()
	return calls, err
}

func (d *ChunkDecoder) toolCall(tc *ToolCall) error {
	prevType := tc.Type
	extra := tc.Extra
	clear(extra)
	*tc = ToolCall{Extra: extra}
	ok, err := d.open('{')
	if !ok || err != nil {
		return err
	}
	for d.dec.PeekKind() != '}' {
		k, err := d.name()
		if err != nil {
			return err
		}
		switch string(k) {
		case "index":
			if d.dec.PeekKind() == 'n' {
				err = d.dec.SkipValue()
				break
			}
			var n int64
			n, err = d.int()
			d.ints = append(d.ints, int(n))
			tc.Index = &d.ints[len(d.ints)-1]
		case "id":
			tc.ID, err = d.str("")
		case "type":
			tc.Type, err = d.str(prevType)
		case "function":
			err = d.function(&tc.Function)
		default:
			err = d.extra(&tc.Extra, k)
		}
		if err != nil {
			return err
		}
	}
	_, err = d.dec.ReadToken()
	return err
}

func (d *ChunkDecoder) function(f *FunctionCall) error {
	ok, err := d.open('{')
	if !ok || err != nil {
		return err
	}
	for d.dec.PeekKind() != '}' {
		k, err := d.name()
		if err != nil {
			return err
		}
		switch string(k) {
		case "name":
			f.Name, err = d.str("")
		case "arguments":
			// Some servers send the arguments as an object, not a string.
			if kind := d.dec.PeekKind(); kind == '{' || kind == '[' {
				var v jsontext.Value
				v, err = d.dec.ReadValue()
				f.Arguments = string(v)
				break
			}
			f.Arguments, err = d.str("")
		default:
			err = d.dec.SkipValue()
		}
		if err != nil {
			return err
		}
	}
	_, err = d.dec.ReadToken()
	return err
}

func (d *ChunkDecoder) usageValue() (*Usage, error) {
	d.usage = Usage{}
	ok, err := d.open('{')
	if !ok || err != nil {
		return nil, err
	}
	u := &d.usage
	for d.dec.PeekKind() != '}' {
		k, err := d.name()
		if err != nil {
			return nil, err
		}
		switch string(k) {
		case "prompt_tokens":
			u.PromptTokens, err = d.int()
		case "completion_tokens":
			u.CompletionTokens, err = d.int()
		case "total_tokens":
			u.TotalTokens, err = d.int()
		case "prompt_tokens_details":
			err = d.ints64(map3{
				"cached_tokens":      &u.PromptTokensDetails.CachedTokens,
				"cache_write_tokens": &u.PromptTokensDetails.CacheWriteTokens,
				"audio_tokens":       &u.PromptTokensDetails.AudioTokens,
			})
		case "completion_tokens_details":
			err = d.ints64(map3{
				"reasoning_tokens":           &u.CompletionTokensDetails.ReasoningTokens,
				"audio_tokens":               &u.CompletionTokensDetails.AudioTokens,
				"accepted_prediction_tokens": &u.CompletionTokensDetails.AcceptedPredictionTokens,
				"rejected_prediction_tokens": &u.CompletionTokensDetails.RejectedPredictionTokens,
			})
		default:
			err = d.extra(&u.Extra, k)
		}
		if err != nil {
			return nil, err
		}
	}
	_, err = d.dec.ReadToken()
	return u, err
}

// map3 names the integer members of a details object; anything else is
// skipped. Usage arrives once per stream, so a small map is fine here.
type map3 map[string]*int64

func (d *ChunkDecoder) ints64(dst map3) error {
	ok, err := d.open('{')
	if !ok || err != nil {
		return err
	}
	for d.dec.PeekKind() != '}' {
		k, err := d.name()
		if err != nil {
			return err
		}
		if p := dst[string(k)]; p != nil {
			*p, err = d.int()
		} else {
			err = d.dec.SkipValue()
		}
		if err != nil {
			return err
		}
	}
	_, err = d.dec.ReadToken()
	return err
}

// errorBody reads an error object or a bare error string.
func (d *ChunkDecoder) errorBody() (ErrorBody, bool, error) {
	var e ErrorBody
	switch d.dec.PeekKind() {
	case '"':
		s, err := d.str("")
		e.Message = s
		return e, true, err
	case '{':
	default:
		return e, false, d.dec.SkipValue()
	}
	if _, err := d.dec.ReadToken(); err != nil {
		return e, false, err
	}
	for d.dec.PeekKind() != '}' {
		k, err := d.name()
		if err != nil {
			return e, false, err
		}
		switch string(k) {
		case "message":
			e.Message, err = d.str("")
		case "type":
			e.Type, err = d.str("")
		case "code":
			e.Code, err = d.scalar()
		case "param":
			e.Param, err = d.scalar()
		default:
			err = d.dec.SkipValue()
		}
		if err != nil {
			return e, false, err
		}
	}
	_, err := d.dec.ReadToken()
	return e, true, err
}

// open consumes '{' or '[' (want) and reports true, or consumes a null or
// mismatched value and reports false.
func (d *ChunkDecoder) open(want jsontext.Kind) (bool, error) {
	switch d.dec.PeekKind() {
	case want:
		_, err := d.dec.ReadToken()
		return err == nil, err
	case jsontext.KindInvalid:
		_, err := d.dec.ReadToken()
		if err == nil {
			err = errNotObject
		}
		return false, err
	}
	return false, d.dec.SkipValue()
}

// name reads an object member name. The bytes are valid until the next read.
func (d *ChunkDecoder) name() ([]byte, error) {
	raw, err := d.dec.ReadValue()
	if err != nil {
		return nil, err
	}
	return d.unquote(raw), nil
}

// str reads a string, returning prev when it is unchanged so repeated
// values cost nothing. null and non-strings read as "".
func (d *ChunkDecoder) str(prev string) (string, error) {
	raw, err := d.dec.ReadValue()
	if err != nil || len(raw) == 0 || raw[0] != '"' {
		return "", err
	}
	b := d.unquote(raw)
	if string(b) == prev {
		return prev, nil
	}
	return string(b), nil
}

// scalar reads a string or the literal text of a number; null reads as "".
func (d *ChunkDecoder) scalar() (string, error) {
	raw, err := d.dec.ReadValue()
	if err != nil || len(raw) == 0 {
		return "", err
	}
	switch raw[0] {
	case '"':
		return string(d.unquote(raw)), nil
	case 'n', '{', '[':
		return "", nil
	}
	return string(raw), nil
}

// int reads an integer; floats are truncated and anything else reads as 0.
func (d *ChunkDecoder) int() (int64, error) {
	raw, err := d.dec.ReadValue()
	if err != nil {
		return 0, err
	}
	var n int64
	neg := len(raw) > 0 && raw[0] == '-'
	digits := raw
	if neg {
		digits = raw[1:]
	}
	for i, c := range digits {
		if c < '0' || c > '9' || i >= 18 {
			if len(raw) == 0 || raw[0] == '"' || raw[0] == 'n' || raw[0] == 't' || raw[0] == 'f' {
				return 0, nil
			}
			f, err := strconv.ParseFloat(string(raw), 64)
			if err != nil {
				return 0, nil
			}
			return int64(f), nil
		}
		n = n*10 + int64(c-'0')
	}
	if neg {
		n = -n
	}
	return n, nil
}

// extra records an unknown member when KeepExtra is set, else skips it.
func (d *ChunkDecoder) extra(m *map[string]jsontext.Value, name []byte) error {
	if !d.KeepExtra {
		return d.dec.SkipValue()
	}
	k := string(name)
	v, err := d.dec.ReadValue()
	if err != nil {
		return err
	}
	if *m == nil {
		*m = make(map[string]jsontext.Value)
	}
	(*m)[k] = v.Clone()
	return nil
}

// unquote strips quotes, unescaping into scratch only when needed.
func (d *ChunkDecoder) unquote(raw []byte) []byte {
	if len(raw) < 2 || raw[0] != '"' {
		return raw
	}
	in := raw[1 : len(raw)-1]
	if bytes.IndexByte(in, '\\') < 0 && utf8.Valid(in) {
		return in
	}
	// Invalid escapes or UTF-8 still yield best-effort output, with
	// invalid bytes replaced by U+FFFD.
	d.scratch, _ = jsontext.AppendUnquote(d.scratch[:0], raw)
	return d.scratch
}
