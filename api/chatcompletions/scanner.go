package chatcompletions

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"math/bits"
	"unicode/utf8"

	"charm.land/fantasy/v2/internal/jsonw"
)

// scanner is a small JSON lexer over bytes held in memory, used instead of
// jsontext.Decoder because a chat-completions delta is ~22 tokens and
// jsontext's per-token state machine was most of the parse cost.
//
// Its invariant: every token it returns or skips is syntactically valid
// JSON (RFC 8259 numbers, strings with valid escapes and no raw control
// bytes, exact literals), and a value it accepts is one jsontext accepts
// with AllowDuplicateNames and AllowInvalidUTF8. Strings come back
// unescaped, with invalid UTF-8 and lone surrogates replaced by U+FFFD as
// jsontext does. FuzzScanner holds it to jsontext.Value.IsValid.
//
// Errors are sticky: after the first, reads return zero values and loops
// end.
type scanner struct {
	b       []byte
	i       int
	depth   int
	err     error
	scratch []byte // unescaped values
	name    []byte // unescaped member names
	fixed   []byte // UTF-8 repairs before unescaping
}

var (
	errSyntax    = errors.New("chatcompletions: malformed JSON")
	errDepth     = errors.New("chatcompletions: JSON nested too deeply")
	errInteger   = errors.New("chatcompletions: expected an integer")
	errToolCalls = errors.New("chatcompletions: tool_calls is not an array")
)

// maxDepth bounds nesting so hostile input cannot grow the stack without
// limit.
const maxDepth = 1000

func (s *scanner) reset(b []byte) {
	s.b, s.i, s.depth, s.err = b, 0, 0, nil
}

func (s *scanner) fail(err error) {
	if s.err == nil {
		s.err = err
	}
	s.i = len(s.b)
}

// peek skips whitespace and returns the next byte, or 0 at the end; a
// literal NUL also reads as 0, and fails wherever a token is expected. It
// stays under the inlining budget with the whole loop inside: a fast path
// plus an out-of-line call costs more than the budget, and an uninlined
// peek was a fifth of the decode.
func (s *scanner) peek() byte {
	for s.i < len(s.b) {
		c := s.b[s.i]
		if c != ' ' && c != '\t' && c != '\n' && c != '\r' {
			return c
		}
		s.i++
	}
	return 0
}

// end checks that only whitespace follows the value.
func (s *scanner) end() error {
	if s.err == nil {
		s.peek()
		if s.i < len(s.b) {
			s.fail(errSyntax)
		}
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
	if s.i >= len(s.b) || s.b[s.i] != '"' {
		if s.peek() != '"' {
			s.fail(errSyntax)
			return nil
		}
	}
	start := s.i
	in, flags, ok := s.rawString()
	if !ok {
		return nil
	}
	end := s.i
	if s.peek() != ':' {
		s.fail(errSyntax)
		return nil
	}
	s.i++
	if flags == 0 {
		return in
	}
	k := s.decode(&s.name, s.b[start:end], flags)
	if k == nil {
		k = []byte{} // the empty name; nil means the object ended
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
		s.rawString()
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

// number consumes a number per RFC 8259: -?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?
func (s *scanner) number() []byte {
	b, i := s.b, s.i
	start := i
	if i < len(b) && b[i] == '-' {
		i++
	}
	switch {
	case i < len(b) && b[i] == '0':
		i++
	case i < len(b) && b[i] >= '1' && b[i] <= '9':
		i = digits(b, i+1)
	default:
		s.fail(errSyntax)
		return nil
	}
	if i < len(b) && b[i] == '.' {
		j := digits(b, i+1)
		if j == i+1 {
			s.fail(errSyntax)
			return nil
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
			s.fail(errSyntax)
			return nil
		}
		i = j
	}
	s.i = i
	return b[start:i]
}

func digits(b []byte, i int) int {
	for i < len(b) && b[i] >= '0' && b[i] <= '9' {
		i++
	}
	return i
}

// String flags from rawString.
const (
	strEscaped = 1 << iota // contains a backslash escape
	strHigh                // contains bytes >= 0x80
)

// rawString consumes a string and returns the bytes between the quotes,
// escapes intact, and what kinds of bytes it saw. The caller has already
// checked the opening quote is current. It rejects raw control bytes and
// malformed escapes; \u escapes need four hex digits, and a lone surrogate
// is allowed (it decodes to U+FFFD).
func (s *scanner) rawString() (in []byte, flags int, ok bool) {
	b := s.b
	start := s.i + 1
	j := start
	for j < len(b) {
		// Skip 8 plain bytes at a time; stop at the first quote,
		// backslash, control or non-ASCII byte.
		if j+8 <= len(b) {
			m := jsonw.Dirty8(loadBytes8(b[j:]))
			if m == 0 {
				j += 8
				continue
			}
			j += bits.TrailingZeros64(m) >> 3
		}
		switch c := b[j]; {
		case c == '"':
			s.i = j + 1
			return b[start:j], flags, true
		case c == '\\':
			flags |= strEscaped
			n := escapeLen(b[j:])
			if n == 0 {
				s.fail(errSyntax)
				return nil, 0, false
			}
			j += n
		case c < ' ':
			s.fail(errSyntax)
			return nil, 0, false
		case c >= utf8.RuneSelf:
			flags |= strHigh
			j++
		default:
			j++
		}
	}
	s.fail(errSyntax)
	return nil, 0, false
}

// escapeLen returns the length of the escape at the start of b, or 0 if
// it is malformed.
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
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
				return 0
			}
		}
		return 6
	}
	return 0
}

func loadBytes8(b []byte) uint64 {
	_ = b[7]
	return uint64(b[0]) | uint64(b[1])<<8 | uint64(b[2])<<16 | uint64(b[3])<<24 |
		uint64(b[4])<<32 | uint64(b[5])<<40 | uint64(b[6])<<48 | uint64(b[7])<<56
}

// decode unescapes the quoted string q, already validated by rawString,
// into *buf, replacing invalid UTF-8 and lone surrogates with U+FFFD.
func (s *scanner) decode(buf *[]byte, q []byte, flags int) []byte {
	if flags&strHigh != 0 && !utf8.Valid(q) {
		s.fixed = appendValidUTF8(s.fixed[:0], q)
		q = s.fixed
	}
	if flags&strEscaped == 0 {
		*buf = append((*buf)[:0], q[1:len(q)-1]...)
		return *buf
	}
	// rawString checked the syntax, so the only error left is a lone
	// surrogate, which AppendUnquote has already replaced.
	*buf, _ = jsontext.AppendUnquote((*buf)[:0], q)
	return *buf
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

// unquoted reads a string and returns its unescaped bytes, valid until
// the next read. ok is false for a non-string value, which is consumed.
func (s *scanner) unquoted() ([]byte, bool) {
	if s.i >= len(s.b) || s.b[s.i] != '"' {
		if s.peek() != '"' {
			s.skip()
			return nil, false
		}
	}
	start := s.i
	in, flags, ok := s.rawString()
	if !ok {
		return nil, false
	}
	if flags == 0 || flags == strHigh && utf8.Valid(in) {
		return in, true
	}
	return s.decode(&s.scratch, s.b[start:s.i], flags), true
}

// str reads a string, returning prev when it is unchanged so repeated
// values cost nothing. null and non-strings read as "".
func (s *scanner) str(prev string) string {
	if s.peek() == '"' && prev != "" {
		// Compare before unescaping: repeats are the norm. prev is valid
		// UTF-8, so equal unescaped bytes are too.
		save := s.i
		if in, flags, ok := s.rawString(); ok && flags&strEscaped == 0 && string(in) == prev {
			return prev
		}
		if s.err != nil {
			return ""
		}
		s.i = save
	}
	b, ok := s.unquoted()
	if !ok || len(b) == 0 {
		return ""
	}
	return string(b)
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

// int reads an int64, or null as 0. A number written as a float counts when
// it is exactly an integer (10.0, 1e3), as in the other APIs (jsonr.Int):
// some compatible proxies send token counts that way. Anything else (a
// string, 1.5, a value past int64) fails the scan: reading "index":"1" as 0
// would merge choice 1 into choice 0 without a word.
func (s *scanner) int() int64 {
	c := s.peek()
	if c == 'n' {
		s.skip()
		return 0
	}
	if c != '-' && (c < '0' || c > '9') {
		s.skip()
		s.fail(errInteger)
		return 0
	}
	raw := s.number()
	if s.err != nil {
		return 0
	}
	n, ok := whole(raw)
	if !ok {
		s.fail(errInteger)
		return 0
	}
	return n
}

// whole is the value of raw, a valid JSON number, when it is exactly an
// int64. It works on the digits, as a float64 rounds counts above 2^53. It
// repeats jsonr.Int, which would link jsontext's decoder into every client
// (10 KiB); TestScannerWholeFloats holds the two together.
func whole(raw []byte) (int64, bool) {
	neg := raw[0] == '-'
	if neg {
		raw = raw[1:]
	}
	var n uint64 // the digits so far, less the trailing zeros
	zeros, exp, frac := 0, 0, false
	for i, c := range raw {
		if c == '.' {
			frac = true
			continue
		}
		if c|0x20 == 'e' {
			e, sign := 0, 1
			for _, c := range raw[i+1:] {
				if c == '-' {
					sign = -1
				} else if c != '+' && e < 1<<30 { // no larger one fits an int64
					e = e*10 + int(c-'0')
				}
			}
			exp += sign * e
			break
		}
		if frac {
			exp--
		}
		zeros++
		if c != '0' {
			if n = scale(n, zeros); n < 1<<64-10 { // else it stays past int64
				n += uint64(c - '0')
			}
			zeros = 0
		}
	}
	exp += zeros
	if n == 0 {
		return 0, true
	}
	n = scale(n, exp)
	if neg {
		return -int64(n), exp >= 0 && n <= 1<<63 //nolint:gosec // range reported by the second result
	}
	return int64(n), exp >= 0 && n < 1<<63 //nolint:gosec // range reported by the second result
}

// scale is n * 10^e, or the largest uint64 when that does not fit.
//
//go:noinline // inlined copies cost binary size
func scale(n uint64, e int) uint64 {
	for ; e > 0 && n > 0; e-- {
		if n > (1<<64-1)/10 {
			return 1<<64 - 1
		}
		n *= 10
	}
	return n
}
