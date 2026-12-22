package chatcompletions

import (
	"bytes"
	"cmp"
	"encoding/json/jsontext"
	"errors"
	"math"
	"strconv"

	"charm.land/fantasy/v2/internal/jsonr"
)

// This file maps chunk JSON onto the wire types; scanner.go is the lexer.

var errNotObject = errors.New("chatcompletions: chunk is not a JSON object")

// ChunkDecoder decodes stream chunks without reflection, reusing its
// buffers and the destination Chunk across calls. Strings that repeat from
// one chunk to the next (id, model, role) are not reallocated.
type ChunkDecoder struct {
	// KeepExtra collects unknown members into the Extra maps. It costs
	// allocations per chunk, so it is off on the hot path.
	KeepExtra bool
	// Member, when set, receives the members the decoder does not model;
	// they are skipped unread otherwise, so the hook costs nothing when nil.
	Member MemberFunc

	s       scanner
	ints    []int
	key     []byte
	usage   Usage
	errBody ErrorBody
	// topExtra, when set, receives bounded top-level members the decoder
	// does not model, compared against what is already there so repeated
	// stream fields cost no allocation. The per-chunk obfuscation padding
	// is skipped: it is noise, not a response field.
	topExtra *map[string]jsontext.Value
}

// MemberFunc receives a member the decoder does not model and the object
// holding it: *Chunk, *Choice, *Delta, *ToolCall or *Usage. value is one
// syntactically valid JSON value (names may repeat, UTF-8 may be invalid).
// name and value are valid only during the call. An error fails the chunk.
type MemberFunc func(in any, name, value []byte) error

// Decode parses data into c. Slices and pointers in c may alias the
// decoder's memory and stay valid only until the next Decode.
func (d *ChunkDecoder) Decode(data []byte, c *Chunk) error {
	d.s.reset(data)
	d.ints = d.ints[:0]
	if err := d.chunk(c); err != nil {
		return err
	}
	return d.s.end()
}

// UnmarshalJSONFrom decodes c with the hand-written scanner, keeping
// unknown members in Extra. The scanner takes duplicate member names and
// invalid UTF-8, as the stream does; dec validates the value first, under
// the caller's options, so pass jsontext.AllowDuplicateNames(true) and
// jsontext.AllowInvalidUTF8(true) to json.Unmarshal to accept the same
// bytes. A decoder's options cannot be changed from inside a method, and
// loosening them silently would make Unmarshal the one decoder here that
// ignores the caller's.
func (c *Chunk) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	raw, err := dec.ReadValue()
	if err != nil {
		return err
	}
	*c = Chunk{}
	d := ChunkDecoder{KeepExtra: true}
	return d.Decode(raw, c)
}

func (d *ChunkDecoder) chunk(c *Chunk) error {
	s := &d.s
	if s.peek() != '{' {
		return errNotObject
	}
	prevID, prevObj, prevModel, prevFP := c.ID, c.Object, c.Model, c.SystemFingerprint
	c.ID, c.Object, c.Model, c.SystemFingerprint, c.Created = "", "", "", "", 0
	c.Usage, c.Error = nil, nil
	clear(c.Extra)
	choices := c.Choices[:0]
	for k := s.first(); k != nil; k = s.next() {
		switch string(k) {
		case "id":
			c.ID = s.str(prevID)
		case "object":
			c.Object = s.str(prevObj)
		case "model":
			c.Model = s.str(prevModel)
		case "system_fingerprint":
			c.SystemFingerprint = s.str(prevFP)
		case "created":
			// Some servers send a fraction; only the seconds are kept.
			if b := s.peek(); '-' <= b && b <= '9' {
				c.Created = int64(s.float())
			} else {
				c.Created = s.int()
			}
		case "choices":
			// A repeated member replaces the first, as json does with
			// duplicate names allowed.
			choices = d.choices(choices[:0])
		case "usage":
			c.Usage = d.usageValue()
		case "error":
			var ok bool
			if d.errBody, ok = s.errorBody(); ok {
				c.Error = &d.errBody
			}
		default:
			d.extra(c, &c.Extra, k, d.topExtra)
		}
	}
	c.Choices = choices
	return s.err
}

func (d *ChunkDecoder) choices(choices []Choice) []Choice {
	s := &d.s
	for ok := s.firstElem(); ok; ok = s.nextElem() {
		n := len(choices)
		if n < cap(choices) {
			choices = choices[:n+1]
		} else {
			choices = append(choices, Choice{})
		}
		d.choice(&choices[n])
	}
	return choices
}

func (d *ChunkDecoder) choice(ch *Choice) {
	s := &d.s
	prevFinish, prevRole := ch.FinishReason, ch.Delta.Role
	ch.Index, ch.FinishReason = 0, ""
	clear(ch.Extra)
	parts := ch.Delta.ReasoningParts
	ch.Delta = Delta{ToolCalls: ch.Delta.ToolCalls[:0], Extra: ch.Delta.Extra}
	if parts != nil { // only hooked streams have any; keep the hot reset small
		ch.Delta.ReasoningParts = parts[:0]
	}
	clear(ch.Delta.Extra)
	for k := s.first(); k != nil; k = s.next() {
		switch string(k) {
		case "index":
			ch.Index = int(s.int())
		case "delta", "message":
			// "message" is a non-streamed reply read as one chunk.
			d.delta(&ch.Delta, prevRole)
		case "finish_reason":
			ch.FinishReason = s.str(prevFinish)
		default:
			d.extra(ch, &ch.Extra, k, nil)
		}
	}
}

func (d *ChunkDecoder) delta(dl *Delta, prevRole string) {
	s := &d.s
	for k := s.first(); k != nil; k = s.next() {
		switch string(k) {
		case "role":
			dl.Role = s.str(prevRole)
		case "content":
			dl.Content = s.text()
		case "reasoning_content":
			dl.ReasoningContent = s.str("")
		case "reasoning":
			dl.Reasoning = s.str("")
		case "reasoning_text":
			dl.ReasoningText = s.str("")
		case "refusal":
			dl.Refusal = s.str("")
		case "tool_calls":
			dl.ToolCalls = d.toolCalls(dl.ToolCalls[:0]) // a repeat replaces
		default:
			d.extra(dl, &dl.Extra, k, nil)
		}
	}
}

func (d *ChunkDecoder) toolCalls(calls []ToolCall) []ToolCall {
	// Every other array here is skipped when it is not one, but a tool call
	// the model made must not vanish: an object where the array belongs
	// would end the turn as tool_calls with no calls.
	if c := d.s.peek(); c != '[' && c != 'n' {
		d.s.skip()
		d.s.fail(errToolCalls)
		return calls
	}
	for ok := d.s.firstElem(); ok; ok = d.s.nextElem() {
		n := len(calls)
		if n < cap(calls) {
			calls = calls[:n+1]
		} else {
			calls = append(calls, ToolCall{})
		}
		d.toolCall(&calls[n])
	}
	return calls
}

func (d *ChunkDecoder) toolCall(tc *ToolCall) {
	s := &d.s
	prevType := tc.Type
	extra := tc.Extra
	clear(extra)
	*tc = ToolCall{Extra: extra}
	for k := s.first(); k != nil; k = s.next() {
		switch string(k) {
		case "index":
			if s.peek() == 'n' {
				s.skip()
				break
			}
			d.ints = append(d.ints, int(s.int()))
			tc.Index = &d.ints[len(d.ints)-1]
		case "id":
			tc.ID = s.str("")
		case "type":
			tc.Type = s.str(prevType)
		case "function":
			for k := s.first(); k != nil; k = s.next() {
				switch string(k) {
				case "name":
					tc.Function.Name = s.str("")
				case "arguments":
					// Some servers send the arguments as an object, not a string.
					if c := s.peek(); c == '{' || c == '[' {
						tc.Function.Arguments = string(s.skip())
						break
					}
					tc.Function.Arguments = s.str("")
				default:
					s.skip()
				}
			}
		default:
			d.extra(tc, &tc.Extra, k, nil)
		}
	}
}

func (d *ChunkDecoder) usageValue() *Usage {
	s := &d.s
	if s.peek() != '{' {
		s.skip()
		return nil
	}
	d.usage = Usage{}
	u := &d.usage
	for k := s.first(); k != nil; k = s.next() {
		switch string(k) {
		case "prompt_tokens":
			u.PromptTokens = s.int()
		case "completion_tokens":
			u.CompletionTokens = s.int()
		case "total_tokens":
			u.TotalTokens = s.int()
		case "prompt_tokens_details":
			p := &u.PromptTokensDetails
			for k := s.first(); k != nil; k = s.next() {
				switch string(k) {
				case "cached_tokens":
					p.CachedTokens = s.int()
				case "cache_write_tokens":
					p.CacheWriteTokens = s.int()
				case "audio_tokens":
					p.AudioTokens = s.int()
				default:
					s.skip()
				}
			}
		case "completion_tokens_details":
			c := &u.CompletionTokensDetails
			for k := s.first(); k != nil; k = s.next() {
				switch string(k) {
				case "reasoning_tokens":
					c.ReasoningTokens = s.int()
				case "audio_tokens":
					c.AudioTokens = s.int()
				case "accepted_prediction_tokens":
					c.AcceptedPredictionTokens = s.int()
				case "rejected_prediction_tokens":
					c.RejectedPredictionTokens = s.int()
				default:
					s.skip()
				}
			}
		case "cost":
			u.Cost = s.cost()
		default:
			d.extra(u, &u.Extra, k, nil)
		}
	}
	return u
}

// extra hands an unmodeled member of in to Member, records it in m when
// KeepExtra is set, and keeps a bounded copy in top, which only the chunk's
// own members have (topExtra, for ResponseInfo.Extra). With none of these
// it skips the member.
func (d *ChunkDecoder) extra(in any, m *map[string]jsontext.Value, name []byte, top *map[string]jsontext.Value) {
	if !d.KeepExtra && d.Member == nil && top == nil {
		d.s.skip()
		return
	}
	// Skipping the value may reuse name's buffer.
	d.key = append(d.key[:0], name...)
	k := d.key
	v := d.s.skip()
	if d.s.err != nil {
		return
	}
	if d.Member != nil {
		if err := d.Member(in, k, v); err != nil {
			d.s.fail(err)
			return
		}
	}
	if d.KeepExtra {
		if *m == nil {
			*m = make(map[string]jsontext.Value)
		}
		(*m)[string(k)] = bytes.Clone(v)
	}
	if top != nil && string(k) != "obfuscation" {
		// The per-chunk obfuscation padding is skipped: it is noise, not a
		// response field. KeepInfoExtra keeps a bounded copy and leaves an
		// unchanged repeated member alone, and its []byte key keeps the
		// lookup from copying.
		jsonr.KeepInfoExtra(top, k, v)
	}
}

// float reads a number; anything else reads as 0, one beyond float64
// (1e999) included, since no JSON encoder downstream can write an infinity.
func (s *scanner) float() float64 {
	if c := s.peek(); c != '-' && (c < '0' || c > '9') {
		s.skip()
		return 0
	}
	f, err := strconv.ParseFloat(string(s.number()), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	return f
}

// cost reads usage.cost: a number, or an object whose usd member is one
// (Hyper also reports hypercredits there).
func (s *scanner) cost() float64 {
	if s.peek() != '{' {
		return s.float()
	}
	var usd float64
	for k := s.first(); k != nil; k = s.next() {
		if string(k) == "usd" {
			usd = s.float()
		} else {
			s.skip()
		}
	}
	return usd
}

// text reads string content, or joins the text parts of array content
// (Mistral streams content as parts).
func (s *scanner) text() string {
	if s.peek() != '[' {
		return s.str("")
	}
	var out []byte
	for ok := s.firstElem(); ok; ok = s.nextElem() {
		var typ, txt string
		for k := s.first(); k != nil; k = s.next() {
			switch string(k) {
			case "type":
				typ = s.str("")
			case "text":
				txt = s.str("")
			default:
				s.skip()
			}
		}
		if typ == "" || typ == PartText {
			out = append(out, txt...)
		}
	}
	return string(out)
}

// errorBody reads an error object or a bare error string. Any other value
// that says anything, such as ["quota"] or 429, is an error too, with its
// raw JSON as the message: dropping it would leave a stream that ends
// "empty" and is retried. null and false mean no error, and ok is false.
func (s *scanner) errorBody() (e ErrorBody, ok bool) {
	switch s.peek() {
	case '"':
		e.Message = s.str("")
		return e, s.err == nil
	case '{':
	default:
		raw := s.skip()
		if s.err != nil || string(raw) == "null" || string(raw) == "false" {
			return e, false
		}
		e.Message = string(raw)
		return e, true
	}
	for k := s.first(); k != nil; k = s.next() {
		switch string(k) {
		case "message":
			e.Message = s.str("")
		case "detail": // FastAPI's, a message only as a string
			e.Message = cmp.Or(e.Message, s.str(""))
		case "type":
			e.Type = s.str("")
		case "code":
			e.Code = s.scalar()
		case "param":
			e.Param = s.scalar()
		case "metadata": // OpenRouter's, read for its raw
			m, _ := s.errorBody()
			e.raw = m.raw
		case "raw": // the upstream's body, as a string or as it is
			if c := s.peek(); c == '{' || c == '[' {
				e.raw = string(s.skip())
			} else {
				e.raw = s.str("")
			}
		default:
			s.skip()
		}
	}
	return e, s.err == nil
}
