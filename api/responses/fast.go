package responses

import (
	"bytes"
	"encoding/json/jsontext"
	"math/bits"
	"unicode/utf8"

	"charm.land/fantasy/v2/internal/jsonr"
	"charm.land/fantasy/v2/internal/jsonw"
)

// fast is the stream decoder's first try: a byte scanner that decodes an
// event in one pass, mirroring StreamEvent.decode member for member.
// jsontext costs about a nanosecond a byte, and lifecycle events echo the
// whole request config (instructions, tools) and, at the end, the whole
// output, so they were most of the time to first token.
//
// It decodes only what it is sure jsontext decodes the same way. On
// anything else (a syntax error, invalid UTF-8, an escaped surrogate or
// member name, a number that is not a small integer, a wrong-typed member,
// deep nesting, trailing bytes) it gives up and the jsontext path decodes
// the event from scratch, so the two differ in speed only, errors
// included. FuzzFastEvent holds it to that.
type fast struct {
	b       []byte
	i       int
	depth   int
	bad     bool
	capture bool // Request.CaptureExtra; off skips unmodeled members unread
	scratch []byte

	// The last ids and model: every lifecycle event repeats the
	// response's, and an item's done event its added event's.
	id, model, itemID string
}

// fastDepth is far below jsontext's limit; deeper events take the slow
// path, which enforces the real one.
const fastDepth = 64

func (f *fast) fail() {
	f.bad = true
	f.i = len(f.b)
}

// event decodes data into e and reports whether it could; when it could
// not, e holds garbage and the caller decodes again.
func (f *fast) event(data []byte, e *StreamEvent) bool {
	f.b, f.i, f.depth, f.bad = data, 0, 0, false
	*e = StreamEvent{}
	if f.peek() != '{' {
		return false // null and non-objects: jsontext decides
	}
	// As in StreamEvent.decode: members after an unhandled type are skipped,
	// and the event keeps its Type alone. A member that fails before type
	// has been seen makes the event decline (f.bad), so the jsontext path,
	// which holds such members until type is known, decides.
	unknown := false
	for k, ok := f.first(); ok; k, ok = f.next() {
		if unknown {
			f.skip()
			continue
		}
		switch string(k) {
		case "type":
			e.Type = f.name()
			unknown = e.Type != "" && !knownEvent(e.Type)
		case "delta":
			e.Delta = f.text()
		case "output_index":
			e.OutputIndex = int(f.int())
		case "content_index":
			e.ContentIndex = int(f.int())
		case "summary_index":
			e.SummaryIndex = int(f.int())
		case "item":
			f.item(&e.Item)
		case "annotation":
			e.Annotation = f.value()
		case "annotation_index":
			e.AnnotationIndex = int(f.int())
		case "response":
			f.response(&e.Response)
		case "error":
			e.failed = f.peek() != 'n'
			f.errorBody(&e.Error)
		case "code":
			e.Error.Code = f.code()
		case "message":
			e.Error.Message = f.text()
		case "param":
			e.Error.Param = f.text()
		default:
			f.skip()
		}
	}
	f.peek()
	if unknown && !f.bad {
		*e = StreamEvent{Type: e.Type}
	}
	return !f.bad && f.i == len(f.b)
}

func (f *fast) response(r *Response) {
	for k, ok := f.first(); ok; k, ok = f.next() {
		switch string(k) {
		case "id":
			r.ID = f.reuse(&f.id)
		case "model":
			r.Model = f.reuse(&f.model)
		case "status":
			r.Status = f.name()
		case "usage":
			f.usage(&r.Usage)
		case "error":
			f.errorBody(&r.Error)
		case "incomplete_details":
			if !f.capture {
				for k, ok := f.first(); ok; k, ok = f.next() {
					if string(k) == "reason" {
						r.IncompleteDetails.Reason = f.text()
					} else {
						f.skip()
					}
				}
				break
			}
			f.peek()
			start := f.i
			for k, ok := f.first(); ok; k, ok = f.next() {
				if string(k) == "reason" {
					r.IncompleteDetails.Reason = f.text()
				} else {
					f.skip()
				}
			}
			if !f.bad {
				jsonr.InfoExtraKey(&r.infoExtra, "incomplete_details", f.b[start:f.i])
			}
		case "service_tier":
			if !f.capture {
				r.ServiceTier = f.text()
				break
			}
			f.peek()
			start := f.i
			r.ServiceTier = f.text()
			if !f.bad {
				jsonr.InfoExtraKey(&r.infoExtra, "service_tier", f.b[start:f.i])
			}
		case "object", "output":
			f.skip()
		default:
			if !f.capture {
				f.skip()
				break
			}
			f.peek()
			start := f.i
			f.skip()
			if !f.bad {
				jsonr.InfoExtra(&r.infoExtra, k, f.b[start:f.i])
			}
		}
	}
}

func (f *fast) usage(u *Usage) {
	for k, ok := f.first(); ok; k, ok = f.next() {
		switch string(k) {
		case "input_tokens":
			u.InputTokens = f.int()
		case "output_tokens":
			u.OutputTokens = f.int()
		case "total_tokens":
			u.TotalTokens = f.int()
		case "input_tokens_details":
			for k, ok := f.first(); ok; k, ok = f.next() {
				switch string(k) {
				case "cached_tokens":
					u.InputTokensDetails.CachedTokens = f.int()
				case "cache_write_tokens":
					u.InputTokensDetails.CacheWriteTokens = f.int()
				default:
					f.skip()
				}
			}
		case "output_tokens_details":
			for k, ok := f.first(); ok; k, ok = f.next() {
				if string(k) == "reasoning_tokens" {
					u.OutputTokensDetails.ReasoningTokens = f.int()
				} else {
					f.skip()
				}
			}
		default:
			f.skip()
		}
	}
}

func (f *fast) errorBody(e *ErrorBody) {
	if f.peek() == '"' {
		e.Message = f.text()
		return
	}
	for k, ok := f.first(); ok; k, ok = f.next() {
		switch string(k) {
		case "type":
			e.Type = f.text()
		case "code":
			e.Code = f.code()
		case "message":
			e.Message = f.text()
		case "param":
			e.Param = f.text()
		case "resets_in_seconds":
			e.ResetsInSeconds = f.int()
		default:
			f.skip()
		}
	}
}

// code reads an error code: a number's literal text, or a string.
func (f *fast) code() string {
	if c := f.peek(); c == '-' || '0' <= c && c <= '9' {
		start := f.i
		f.number()
		if f.bad {
			return ""
		}
		return string(f.b[start:f.i])
	}
	return f.text()
}

// item is Item.decodeValue without full: a pass for the type (the last
// one counts, as there), then Raw for opaque types or the members.
func (f *fast) item(it *Item) {
	*it = Item{}
	switch f.peek() {
	case 'n':
		f.lit("null")
		return
	case '{':
	default:
		f.fail()
		return
	}
	start := f.i
	typ := ""
	for k, ok := f.first(); ok; k, ok = f.next() {
		if string(k) == "type" {
			typ = f.name()
		} else {
			f.skip()
		}
	}
	if f.bad {
		return
	}
	if opaque(typ) {
		*it = Item{Type: typ, Raw: bytes.Clone(f.b[start:f.i])}
		return
	}
	f.i = start
	for k, ok := f.first(); ok; k, ok = f.next() {
		switch string(k) {
		case "type":
			it.Type = f.name()
		case "id":
			it.ID = f.reuse(&f.itemID)
		case "role":
			it.Role = f.name()
		case "status":
			it.Status = f.name()
		case "content":
			f.content(&it.Content)
		case "call_id":
			it.CallID = f.text()
		case "name":
			it.Name = f.text()
		case "arguments":
			it.Arguments = f.text()
		case "output":
			f.content(&it.Output)
		case "summary":
			it.Summary = f.parts()
		case "encrypted_content":
			it.EncryptedContent = f.text()
		default:
			f.skip()
		}
	}
}

func (f *fast) content(c *Content) {
	*c = Content{}
	switch f.peek() {
	case 'n':
		f.lit("null")
	case '"':
		c.Text = f.text()
	case '[':
		c.Parts = f.parts()
	default:
		f.fail()
	}
}

func (f *fast) parts() []ContentPart {
	switch f.peek() {
	case 'n':
		f.lit("null")
		return nil
	case '[':
	default:
		f.fail()
		return nil
	}
	parts := []ContentPart{}
	for ok := f.firstElem(); ok; ok = f.nextElem() {
		var p ContentPart
		for k, ok := f.first(); ok; k, ok = f.next() {
			switch string(k) {
			case "type":
				p.Type = f.name()
			case "text":
				p.Text = f.text()
			case "refusal":
				p.Refusal = f.text()
			case "image_url":
				p.ImageURL = f.text()
			case "detail":
				p.Detail = f.text()
			case "file_id":
				p.FileID = f.text()
			case "file_data":
				p.FileData = f.text()
			case "file_url":
				p.FileURL = f.text()
			case "filename":
				p.Filename = f.text()
			case "annotations":
				p.Annotations = f.value()
			default:
				f.skip()
			}
		}
		parts = append(parts, p)
	}
	return parts
}

// value reads any JSON value as its exact bytes, a copy, as
// jsontext.Decoder.ReadValue returns them: no leading or trailing
// whitespace, everything inside as sent.
func (f *fast) value() jsontext.Value {
	f.peek()
	start := f.i
	f.skip()
	if f.bad {
		return nil
	}
	return bytes.Clone(f.b[start:f.i])
}

// peek skips whitespace and returns the next byte, 0 at the end. The
// whole loop fits the inlining budget.
func (f *fast) peek() byte {
	for f.i < len(f.b) {
		c := f.b[f.i]
		if c > ' ' || c != ' ' && c != '\t' && c != '\n' && c != '\r' {
			return c
		}
		f.i++
	}
	return 0
}

// first enters an object, null reading as empty, and returns its first
// member name; ok is false at the end. Like jsonr.Object, any other kind
// is an error, here a failure.
func (f *fast) first() (name []byte, ok bool) {
	switch f.peek() {
	case 'n':
		f.lit("null")
		return nil, false
	case '{':
	default:
		f.fail()
		return nil, false
	}
	f.i++
	if f.depth++; f.depth > fastDepth {
		f.fail()
		return nil, false
	}
	if f.peek() == '}' {
		f.i++
		f.depth--
		return nil, false
	}
	return f.key()
}

func (f *fast) next() (name []byte, ok bool) {
	switch f.peek() {
	case ',':
		f.i++
		return f.key()
	case '}':
		f.i++
		f.depth--
		return nil, false
	}
	f.fail()
	return nil, false
}

// key reads a member name and its colon. Escaped names are rare enough
// to leave to jsontext.
func (f *fast) key() ([]byte, bool) {
	k, esc := f.str()
	if esc || f.peek() != ':' {
		f.fail()
		return nil, false
	}
	f.i++
	return k, !f.bad
}

func (f *fast) firstElem() bool {
	f.i++ // the caller saw '['
	if f.depth++; f.depth > fastDepth {
		f.fail()
		return false
	}
	if f.peek() == ']' {
		f.i++
		f.depth--
		return false
	}
	return !f.bad
}

func (f *fast) nextElem() bool {
	switch f.peek() {
	case ',':
		f.i++
		return true
	case ']':
		f.i++
		f.depth--
		return false
	}
	f.fail()
	return false
}

// skip consumes any value, checking it.
func (f *fast) skip() {
	switch f.peek() {
	case '{':
		for _, ok := f.first(); ok; _, ok = f.next() {
			f.skip()
		}
	case '[':
		for ok := f.firstElem(); ok; ok = f.nextElem() {
			f.skip()
		}
	case '"':
		f.str()
	case 't':
		f.lit("true")
	case 'f':
		f.lit("false")
	case 'n':
		f.lit("null")
	default:
		f.number()
	}
}

func (f *fast) lit(s string) {
	if !bytes.HasPrefix(f.b[f.i:], []byte(s)) {
		f.fail()
		return
	}
	f.i += len(s)
}

// number consumes -?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?
func (f *fast) number() {
	b, i := f.b, f.i
	if i < len(b) && b[i] == '-' {
		i++
	}
	switch {
	case i < len(b) && b[i] == '0':
		i++
	case i < len(b) && '1' <= b[i] && b[i] <= '9':
		i = digits(b, i+1)
	default:
		f.fail()
		return
	}
	if i < len(b) && b[i] == '.' {
		j := digits(b, i+1)
		if j == i+1 {
			f.fail()
			return
		}
		i = j
	}
	if i < len(b) && (b[i] == 'e' || b[i] == 'E') {
		i++
		if i < len(b) && (b[i] == '+' || b[i] == '-') {
			i++
		}
		j := digits(b, i)
		if j == i {
			f.fail()
			return
		}
		i = j
	}
	f.i = i
}

func digits(b []byte, i int) int {
	for i < len(b) && '0' <= b[i] && b[i] <= '9' {
		i++
	}
	return i
}

// int reads null as 0 or an integer of up to 18 digits, which
// jsontext.Token.Int reads the same; fractions, exponents and larger
// numbers are left to it.
func (f *fast) int() int64 {
	switch c := f.peek(); {
	case c == 'n':
		f.lit("null")
		return 0
	case c != '-' && (c < '0' || c > '9'):
		f.fail()
		return 0
	}
	b, i := f.b, f.i
	neg := b[i] == '-'
	if neg {
		i++
	}
	start := i
	var n int64
	for ; i < len(b) && '0' <= b[i] && b[i] <= '9'; i++ {
		n = n*10 + int64(b[i]-'0')
	}
	if d := i - start; d == 0 || d > 18 || d > 1 && b[start] == '0' ||
		i < len(b) && (b[i] == '.' || b[i] == 'e' || b[i] == 'E') {
		f.fail()
		return 0
	}
	f.i = i
	if neg {
		n = -n
	}
	return n
}

// str consumes a string and returns the bytes between the quotes, escapes
// intact, and whether it has any. It fails on control bytes, malformed
// escapes, escaped surrogates and invalid UTF-8.
func (f *fast) str() ([]byte, bool) {
	if f.peek() != '"' {
		f.fail()
		return nil, false
	}
	b := f.b
	start := f.i + 1
	esc, high := false, false
	for j := start; j < len(b); {
		// 8 plain bytes at a time; stop at a quote, backslash, control
		// or non-ASCII byte.
		if j+8 <= len(b) {
			m := jsonw.Dirty8(load8(b[j:]))
			if m == 0 {
				j += 8
				continue
			}
			j += bits.TrailingZeros64(m) >> 3
		}
		switch c := b[j]; {
		case c == '"':
			f.i = j + 1
			s := b[start:j]
			if high && !utf8.Valid(s) {
				f.fail()
				return nil, false
			}
			return s, esc
		case c == '\\':
			n := escapeLen(b[j:])
			if n == 0 {
				f.fail()
				return nil, false
			}
			esc = true
			j += n
		case c < ' ':
			f.fail()
			return nil, false
		case c >= utf8.RuneSelf:
			high = true
			j++
		default:
			j++
		}
	}
	f.fail()
	return nil, false
}

// escapeLen returns the length of the escape at the start of b, or 0 if
// it is malformed or a surrogate, whose pairing jsontext checks.
func escapeLen(b []byte) int {
	if len(b) < 2 {
		return 0
	}
	switch b[1] {
	case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
		return 2
	case 'u':
		if len(b) < 6 {
			return 0
		}
		for _, c := range b[2:6] {
			if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F') {
				return 0
			}
		}
		if b[2]|0x20 == 'd' && b[3] >= '8' {
			return 0 // D800-DFFF; b[3] is a hex digit, so >= '8' covers 8-9, A-F, a-f
		}
		return 6
	}
	return 0
}

func load8(b []byte) uint64 {
	_ = b[7]
	return uint64(b[0]) | uint64(b[1])<<8 | uint64(b[2])<<16 | uint64(b[3])<<24 |
		uint64(b[4])<<32 | uint64(b[5])<<40 | uint64(b[6])<<48 | uint64(b[7])<<56
}

// raw reads a string, or null, and returns its unescaped bytes, valid
// until the next read; other kinds fail, as jsonr.Str errors.
func (f *fast) raw() []byte {
	switch f.peek() {
	case 'n':
		f.lit("null")
		return nil
	case '"':
	default:
		f.fail()
		return nil
	}
	start := f.i
	s, esc := f.str()
	if !esc || f.bad {
		return s
	}
	var err error
	if f.scratch, err = jsontext.AppendUnquote(f.scratch[:0], f.b[start:f.i]); err != nil {
		f.fail()
		return nil
	}
	return f.scratch
}

// text is jsonr.String.
func (f *fast) text() string {
	if b := f.raw(); len(b) > 0 {
		return string(b)
	}
	return ""
}

// reuse is text, returning *prev instead of a copy when they are equal
// and remembering the value otherwise.
func (f *fast) reuse(prev *string) string {
	b := f.raw()
	if len(b) == 0 {
		return ""
	}
	if string(b) != *prev {
		*prev = string(b)
	}
	return *prev
}

// name is jsonr.Name with the package's names.
func (f *fast) name() string {
	b := f.raw()
	if len(b) == 0 {
		return ""
	}
	for _, n := range names {
		if string(b) == n {
			return n
		}
	}
	return string(b)
}
