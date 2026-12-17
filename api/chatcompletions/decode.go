package chatcompletions

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"math/bits"
	"unicode/utf8"
)

// Chunks are decoded by a small scanner over the SSE data bytes rather than
// jsontext.Decoder. A chat-completions delta is ~22 JSON tokens (id,
// object, created, model, choices, index, delta, finish_reason...) against
// ~14 for an Anthropic delta, and jsontext's per-token state machine was
// most of the parse cost. The scanner checks structure as it goes and
// rejects malformed input; FuzzChunkDecoder holds it to jsontext's results.

var (
	errNotObject = errors.New("chatcompletions: chunk is not a JSON object")
	errSyntax    = errors.New("chatcompletions: malformed JSON")
	errDepth     = errors.New("chatcompletions: JSON nested too deeply")
)

// maxDepth bounds nesting in skipped values so hostile input cannot grow
// the stack without limit.
const maxDepth = 1000

// ChunkDecoder decodes stream chunks without reflection, reusing its
// buffers and the destination Chunk across calls. Strings that repeat from
// one chunk to the next (id, model, role) are not reallocated.
type ChunkDecoder struct {
	// KeepExtra collects unknown members into the Extra maps. It costs
	// allocations per chunk, so it is off on the hot path.
	KeepExtra bool

	s       scanner
	ints    []int
	usage   Usage
	errBody ErrorBody
}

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
// unknown members in Extra.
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
			c.Created = s.int()
		case "choices":
			choices = d.choices(choices)
		case "usage":
			c.Usage = d.usageValue()
		case "error":
			var ok bool
			if d.errBody, ok = s.errorBody(); ok {
				c.Error = &d.errBody
			}
		default:
			d.extra(&c.Extra, k)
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
	ch.Delta = Delta{ToolCalls: ch.Delta.ToolCalls[:0], Extra: ch.Delta.Extra}
	clear(ch.Delta.Extra)
	for k := s.first(); k != nil; k = s.next() {
		switch string(k) {
		case "index":
			ch.Index = int(s.int())
		case "delta":
			d.delta(&ch.Delta, prevRole)
		case "finish_reason":
			ch.FinishReason = s.str(prevFinish)
		default:
			d.extra(&ch.Extra, k)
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
			dl.ToolCalls = d.toolCalls(dl.ToolCalls)
		default:
			d.extra(&dl.Extra, k)
		}
	}
}

func (d *ChunkDecoder) toolCalls(calls []ToolCall) []ToolCall {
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
			d.extra(&tc.Extra, k)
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
		default:
			d.extra(&u.Extra, k)
		}
	}
	return u
}

// extra records an unknown member when KeepExtra is set, else skips it.
func (d *ChunkDecoder) extra(m *map[string]jsontext.Value, name []byte) {
	if !d.KeepExtra {
		d.s.skip()
		return
	}
	k := string(name)
	v := d.s.skip()
	if d.s.err != nil {
		return
	}
	if *m == nil {
		*m = make(map[string]jsontext.Value)
	}
	(*m)[k] = bytes.Clone(v)
}

// scanner walks one JSON value held in memory. Errors are sticky: after
// the first, every read returns zero values and loops end.
type scanner struct {
	b       []byte
	i       int
	depth   int
	err     error
	scratch []byte
	fixed   []byte
	name    []byte
}

func (s *scanner) reset(b []byte) {
	s.b, s.i, s.depth, s.err = b, 0, 0, nil
}

func (s *scanner) fail(err error) {
	if s.err == nil {
		s.err = err
	}
	s.i = len(s.b)
}

// peek skips whitespace and returns the next byte, or 0 at the end. The
// fast path (no whitespace, as servers send it) inlines.
func (s *scanner) peek() byte {
	if s.i < len(s.b) && s.b[s.i] > ' ' {
		return s.b[s.i]
	}
	return s.peekSlow()
}

//go:noinline
func (s *scanner) peekSlow() byte {
	for s.i < len(s.b) {
		switch c := s.b[s.i]; c {
		case ' ', '\t', '\n', '\r':
			s.i++
		default:
			return c
		}
	}
	return 0
}

// end checks nothing but whitespace follows the value.
func (s *scanner) end() error {
	if s.err == nil && s.peek() != 0 {
		s.fail(errSyntax)
	}
	return s.err
}

// first enters an object and returns its first member name; the caller
// consumes each value, then calls next. null, or any non-object, is
// skipped and yields nil. Names are valid until the next read.
func (s *scanner) first() []byte {
	if s.peek() != '{' {
		s.skip()
		return nil
	}
	s.i++
	if s.enter() {
		return nil
	}
	if s.peek() == '}' {
		s.i++
		s.depth--
		return nil
	}
	return s.key()
}

// next returns the following member name, or nil at the object's end.
func (s *scanner) next() []byte {
	switch s.peek() {
	case ',':
		s.i++
		return s.key()
	case '}':
		s.i++
		s.depth--
		return nil
	}
	s.fail(errSyntax)
	return nil
}

func (s *scanner) key() []byte {
	s.peek()
	start := s.i
	k, flags, ok := s.rawString()
	end := s.i
	if !ok || s.peek() != ':' {
		s.fail(errSyntax)
		return nil
	}
	s.i++
	if flags&strEscaped != 0 {
		var err error
		if s.name, err = jsontext.AppendUnquote(s.name[:0], s.b[start:end]); err != nil {
			s.fail(errSyntax)
			return nil
		}
		return s.name
	}
	return k
}

// firstElem enters an array and reports whether it has an element; the
// caller consumes each one, then calls nextElem. null, or any non-array,
// is skipped.
func (s *scanner) firstElem() bool {
	if s.peek() != '[' {
		s.skip()
		return false
	}
	s.i++
	if s.enter() {
		return false
	}
	if s.peek() == ']' {
		s.i++
		s.depth--
		return false
	}
	return true
}

func (s *scanner) nextElem() bool {
	switch s.peek() {
	case ',':
		s.i++
		return true
	case ']':
		s.i++
		s.depth--
		return false
	}
	s.fail(errSyntax)
	return false
}

func (s *scanner) enter() bool {
	if s.depth++; s.depth > maxDepth {
		s.fail(errDepth)
		return true
	}
	return false
}

// skip consumes any value and returns its raw bytes.
func (s *scanner) skip() []byte {
	c := s.peek()
	start := s.i
	switch c {
	case '{':
		for k := s.first(); k != nil; k = s.next() {
			s.skip()
		}
	case '[':
		for ok := s.firstElem(); ok; ok = s.nextElem() {
			s.skip()
		}
	case '"':
		if _, _, ok := s.rawString(); !ok {
			s.fail(errSyntax)
		}
	case 't':
		s.literal("true")
	case 'f':
		s.literal("false")
	case 'n':
		s.literal("null")
	default:
		s.number()
	}
	if s.err != nil {
		return nil
	}
	return s.b[start:s.i]
}

func (s *scanner) literal(lit string) {
	if !bytes.HasPrefix(s.b[s.i:], []byte(lit)) {
		s.fail(errSyntax)
		return
	}
	s.i += len(lit)
}

// number consumes a JSON number and returns its text.
func (s *scanner) number() []byte {
	start := s.i
	for s.i < len(s.b) {
		switch c := s.b[s.i]; {
		case c >= '0' && c <= '9', c == '-', c == '+', c == '.', c == 'e', c == 'E':
			s.i++
			continue
		}
		break
	}
	n := s.b[start:s.i]
	if len(n) == 0 || !(n[0] == '-' || n[0] >= '0' && n[0] <= '9') {
		s.fail(errSyntax)
		return nil
	}
	return n
}

// String flags from rawString.
const (
	strEscaped = 1 << iota // contains a backslash escape
	strHigh                // contains bytes >= 0x80
)

// rawString consumes a string and returns the bytes between the quotes,
// escapes intact, and what kinds of bytes it saw. One pass: strings in
// chunks are short, so a byte loop beats IndexByte calls.
func (s *scanner) rawString() (in []byte, flags int, ok bool) {
	if s.peek() != '"' {
		return nil, 0, false
	}
	b := s.b
	start := s.i + 1
	for j := start; j < len(b); j++ {
		// Skip 8 plain bytes at a time; stop at the first quote,
		// backslash or non-ASCII byte.
		for j+8 <= len(b) {
			m := special8(loadBytes8(b[j:]))
			if m == 0 {
				j += 8
				continue
			}
			j += bits.TrailingZeros64(m) >> 3
			break
		}
		if j >= len(b) {
			break
		}
		switch c := b[j]; {
		case c == '"':
			s.i = j + 1
			return b[start:j], flags, true
		case c == '\\':
			flags |= strEscaped
			j++ // the escaped byte cannot end the string
		case c >= utf8.RuneSelf:
			flags |= strHigh
		}
	}
	s.fail(errSyntax)
	return nil, 0, false
}

// special8 sets the high bit of each byte in x that is '"', '\\' or
// non-ASCII; only the lowest set bit is exact, which is all rawString needs.
func special8(x uint64) uint64 {
	q := x ^ (lsb * '"')
	b := x ^ (lsb * '\\')
	return ((q-lsb)&^q | (b-lsb)&^b | x) & msb
}

func loadBytes8(b []byte) uint64 {
	_ = b[7]
	return uint64(b[0]) | uint64(b[1])<<8 | uint64(b[2])<<16 | uint64(b[3])<<24 |
		uint64(b[4])<<32 | uint64(b[5])<<40 | uint64(b[6])<<48 | uint64(b[7])<<56
}

// unquoted reads a string and returns its unescaped bytes, valid until
// the next read. ok is false for a non-string value, which is consumed.
// Invalid UTF-8 becomes U+FFFD, one per bad byte, as jsontext does.
func (s *scanner) unquoted() ([]byte, bool) {
	if s.peek() != '"' {
		s.skip()
		return nil, false
	}
	start := s.i
	in, flags, ok := s.rawString()
	if !ok {
		return nil, false
	}
	valid := flags&strHigh == 0 || utf8.Valid(in)
	if flags&strEscaped == 0 && valid {
		return in, true
	}
	quoted := s.b[start:s.i]
	if !valid {
		s.fixed = appendValidUTF8(s.fixed[:0], quoted)
		quoted = s.fixed
		if flags&strEscaped == 0 {
			return quoted[1 : len(quoted)-1], true
		}
	}
	var err error
	if s.scratch, err = jsontext.AppendUnquote(s.scratch[:0], quoted); err != nil {
		s.fail(errSyntax) // a bad escape or a raw control character
		return nil, false
	}
	return s.scratch, true
}

func appendValidUTF8(dst, b []byte) []byte {
	for len(b) > 0 {
		r, n := utf8.DecodeRune(b)
		if r == utf8.RuneError && n == 1 {
			dst = append(dst, "\uFFFD"...)
		} else {
			dst = append(dst, b[:n]...)
		}
		b = b[n:]
	}
	return dst
}

// str reads a string, returning prev when it is unchanged so repeated
// values cost nothing. null and non-strings read as "".
func (s *scanner) str(prev string) string {
	if s.peek() == '"' && prev != "" {
		// Compare before unescaping and validating: repeats are the norm.
		save := s.i
		if in, flags, ok := s.rawString(); ok && flags&strEscaped == 0 && string(in) == prev {
			return prev
		}
		s.i = save
	}
	b, ok := s.unquoted()
	if !ok || len(b) == 0 {
		return ""
	}
	return string(b)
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

// scalar reads a string or the literal text of a number; anything else
// reads as "".
func (s *scanner) scalar() string {
	switch c := s.peek(); {
	case c == '"':
		return s.str("")
	case c == '-' || c >= '0' && c <= '9':
		return string(s.number())
	}
	s.skip()
	return ""
}

// int reads an integer. A fraction is truncated; exponents, overflow and
// non-numbers read as 0 (token counts and indexes never need them).
func (s *scanner) int() int64 {
	if c := s.peek(); c != '-' && (c < '0' || c > '9') {
		s.skip()
		return 0
	}
	raw := s.number()
	neg := len(raw) > 0 && raw[0] == '-'
	if neg {
		raw = raw[1:]
	}
	var n int64
	for i, c := range raw {
		if c == '.' && bytes.IndexAny(raw[i:], "eE") < 0 {
			break
		}
		if c < '0' || c > '9' || i >= 18 {
			return 0
		}
		n = n*10 + int64(c-'0')
	}
	if neg {
		n = -n
	}
	return n
}

// errorBody reads an error object or a bare error string; ok is false
// for anything else, which is consumed.
func (s *scanner) errorBody() (e ErrorBody, ok bool) {
	switch s.peek() {
	case '"':
		e.Message = s.str("")
		return e, s.err == nil
	case '{':
	default:
		s.skip()
		return e, false
	}
	for k := s.first(); k != nil; k = s.next() {
		switch string(k) {
		case "message":
			e.Message = s.str("")
		case "type":
			e.Type = s.str("")
		case "code":
			e.Code = s.scalar()
		case "param":
			e.Param = s.scalar()
		default:
			s.skip()
		}
	}
	return e, s.err == nil
}
