package object

import (
	"encoding/json/jsontext"
	"fmt"
	"unicode/utf8"
)

// closer turns a growing prefix of a JSON document into the longest valid
// JSON document the prefix proves, so a stream of deltas can be decoded
// into a typed value before it is complete.
//
// The closed document keeps every member and element that is complete,
// and every container that has been opened (closed here with the brackets
// the stream has not sent yet). It drops what is not yet known: an
// unterminated string, a number that touches the end of the prefix (12
// may become 123), a literal that is still being spelled, and an object
// member whose name has arrived without its value. It never invents a
// value, so every string and number in the output is one the final
// document contains, and the output only ever grows: a later prefix's
// document extends an earlier one's by appending, apart from the closing
// brackets.
//
// With a schema, the closer also fails early on what the final strict
// decode would reject: a member the schema forbids, or a value whose kind
// the schema does not allow. It does not check required members; a
// partial document is missing them by definition.
//
// A closer costs O(delta) per feed, however long the document: it keeps
// the scanner state (open containers, how far the current token has been
// verified) between calls. Bytes after the root value are ignored.
type closer struct {
	root *shape // nil: any document

	buf     []byte // fed bytes not yet consumed
	off     int    // start of the unconsumed token in buf
	n       int    // bytes of the document dropped from buf before off
	scanned int    // bytes of the current token past off already verified
	esc     bool   // the current string is just after a backslash
	hex     uint8  // hex digits still owed by a \u escape in the current string
	uval    uint16 // value of the \u escape being read
	sur     uint8  // 1, 2: a high surrogate wants \u next; 3: reading the low half
	utf     int    // bytes of the current string already checked as UTF-8
	special bool   // the current string has an escape or a non-ASCII byte

	state uint8
	stack []frame
	out   []byte // emitted document so far, without pending closing brackets
	last  int    // len(out)+len(stack) when changed last reported
	err   error

	key      []byte // raw token of the pending member name, quotes included
	keyShape *shape
	name     []byte // scratch for decoded names
}

type frame struct {
	shape *shape
	array bool
	n     int // members emitted
}

const (
	sValue    uint8 = iota // a value (the root, after a colon, after a comma in an array)
	sObjFirst              // after "{": a name or "}"
	sObjKey                // after ",": a name
	sObjColon
	sObjNext  // after a member: "," or "}"
	sArrFirst // after "[": a value or "]"
	sArrNext  // after an element: "," or "]"
	sDone
)

// maxDepth is encoding/json/jsontext's own nesting limit.
const maxDepth = 10000

func newCloser(schema jsontext.Value) (*closer, error) {
	c := &closer{}
	if len(schema) > 0 {
		s, err := parseShape(schema)
		if err != nil {
			return nil, fmt.Errorf("object: schema: %w", err)
		}
		c.root = s
	}
	return c, nil
}

// reset starts a new document, keeping buffers and the schema.
func (c *closer) reset() {
	*c = closer{root: c.root, buf: c.buf[:0], stack: c.stack[:0], out: c.out[:0], key: c.key[:0], name: c.name[:0]}
}

// feed appends the next bytes of the document and scans them. After an
// error every later call returns it.
func (c *closer) feed(delta string) error {
	if c.err != nil {
		return c.err
	}
	c.buf = append(c.buf, delta...)
	c.err = c.run()
	if c.off > 4096 && c.off > len(c.buf)/2 {
		c.n += c.off
		c.buf = c.buf[:copy(c.buf, c.buf[c.off:])]
		c.off = 0
	}
	return c.err
}

// closed returns the closed document, or nil before the root value has
// opened, and whether it differs from the last call's. The bytes are
// valid until the next feed or closed.
func (c *closer) closed() (doc []byte, changed bool) {
	// A real closing bracket replaces a virtual one: the document only
	// changes when out and the open containers together grow.
	changed = len(c.out)+len(c.stack) != c.last
	c.last = len(c.out) + len(c.stack)
	if len(c.out) == 0 {
		return nil, changed
	}
	n := len(c.out)
	for i := len(c.stack) - 1; i >= 0; i-- {
		if c.stack[i].array {
			c.out = append(c.out, ']')
		} else {
			c.out = append(c.out, '}')
		}
	}
	doc = c.out
	c.out = c.out[:n]
	return doc, changed
}

func isSpace(b byte) bool { return b == ' ' || b == '\t' || b == '\n' || b == '\r' }

func (c *closer) fail(format string, args ...any) error {
	return fmt.Errorf("object: invalid JSON at byte %d: %s", c.pos(), fmt.Sprintf(format, args...))
}

// pos is the document offset of the current token, for messages.
func (c *closer) pos() int { return c.n + c.off }

func (c *closer) run() error {
	for {
		for c.scanned == 0 && c.off < len(c.buf) && isSpace(c.buf[c.off]) {
			c.off++
		}
		if c.off >= len(c.buf) {
			c.n += c.off
			c.buf, c.off = c.buf[:0], 0
			return nil
		}
		b := c.buf[c.off]
		switch c.state {
		case sDone:
			c.n += len(c.buf)
			c.buf, c.off = c.buf[:0], 0
			return nil
		case sObjColon:
			if b != ':' {
				return c.fail("expected ':', found %q", b)
			}
			c.off++
			c.state = sValue
		case sObjFirst, sObjKey:
			if b == '}' && c.state == sObjFirst {
				c.closeFrame()
				continue
			}
			if b != '"' {
				return c.fail("expected a member name, found %q", b)
			}
			tok, ok, err := c.str()
			if err != nil || !ok {
				return err
			}
			if err := c.setKey(tok); err != nil {
				return err
			}
			c.consume(len(tok))
			c.state = sObjColon
		case sObjNext:
			switch b {
			case ',':
				c.state = sObjKey
			case '}':
				c.closeFrame()
				continue
			default:
				return c.fail("expected ',' or '}', found %q", b)
			}
			c.off++
		case sArrNext:
			switch b {
			case ',':
				c.state = sValue
			case ']':
				c.closeFrame()
				continue
			default:
				return c.fail("expected ',' or ']', found %q", b)
			}
			c.off++
		case sArrFirst, sValue:
			if b == ']' && c.state == sArrFirst {
				c.closeFrame()
				continue
			}
			done, err := c.value(b)
			if err != nil || !done {
				return err
			}
		}
	}
}

// consume drops n scanned bytes of the finished token.
func (c *closer) consume(n int) {
	c.off += n
	c.scanned = 0
	c.esc, c.special, c.hex, c.utf, c.sur = false, false, 0, 0, 0
}

func (c *closer) top() *frame { return &c.stack[len(c.stack)-1] }

// afterValue is the state once a value has finished inside the top frame.
func (c *closer) afterValue() {
	switch {
	case len(c.stack) == 0:
		c.state = sDone
	case c.top().array:
		c.state = sArrNext
	default:
		c.state = sObjNext
	}
}

func (c *closer) closeFrame() {
	if c.top().array {
		c.out = append(c.out, ']')
	} else {
		c.out = append(c.out, '}')
	}
	c.stack = c.stack[:len(c.stack)-1]
	c.off++
	c.afterValue()
}

// valueShape is the schema of the value about to start.
func (c *closer) valueShape() *shape {
	if len(c.stack) == 0 {
		return c.root
	}
	if f := c.top(); f.array {
		return f.shape.elem()
	}
	return c.keyShape
}

// prefix emits what precedes a value in the output: the comma and the
// member name.
func (c *closer) prefix() {
	if len(c.stack) == 0 {
		return
	}
	f := c.top()
	if f.n > 0 {
		c.out = append(c.out, ',')
	}
	f.n++
	if !f.array {
		c.out = append(c.out, c.key...)
		c.out = append(c.out, ':')
	}
}

// value scans one value starting with b. It reports false when the value
// is incomplete and the scan must wait for more bytes.
func (c *closer) value(b byte) (done bool, err error) {
	k := kindOf(b)
	if k == 0 {
		return false, c.fail("unexpected %q", b)
	}
	if s := c.valueShape(); s != nil {
		if s.never {
			return false, c.fail("the schema allows no value here")
		}
		if k != kNull && !s.kinds.accepts(k) {
			return false, c.fail("%s where the schema wants %s", k, s.kinds)
		}
	}
	switch k {
	case kObject, kArray:
		if len(c.stack) >= maxDepth {
			return false, c.fail("nesting too deep")
		}
		c.prefix()
		c.out = append(c.out, b)
		c.stack = append(c.stack, frame{shape: c.valueShape(), array: k == kArray})
		c.state = sObjFirst
		if k == kArray {
			c.state = sArrFirst
		}
		c.off++
		return true, nil
	}
	var tok []byte
	var ok bool
	switch k {
	case kString:
		tok, ok, err = c.str()
	case kNumber:
		tok, ok, err = c.number()
	default:
		tok, ok, err = c.literal()
	}
	if err != nil || !ok {
		return false, err
	}
	if k == kNumber {
		if s := c.valueShape(); s != nil && s.kinds != 0 && s.kinds&kNumber == 0 && !validIntegral(tok) {
			return false, c.fail("number %s where the schema wants %s", tok, s.kinds)
		}
	}
	c.prefix()
	c.out = append(c.out, tok...)
	c.consume(len(tok))
	c.afterValue()
	return true, nil
}

// str scans a string token starting at c.off, resuming where the last
// call stopped. It rejects bad escapes, control characters and invalid
// UTF-8 as soon as they arrive, as jsontext does; what needs the whole
// string (unpaired surrogates) is checked once it ends.
func (c *closer) str() (tok []byte, ok bool, err error) {
	start := c.off + max(c.scanned, 1)
	i, hi := start, false
	for ; i < len(c.buf); i++ {
		b := c.buf[i]
		switch {
		case c.hex > 0:
			if !isHex(b) {
				return nil, false, c.fail("invalid \\u escape")
			}
			c.hex--
			c.uval = c.uval<<4 | uint16(hexVal(b))
			if c.hex == 0 && !c.surrogate() {
				return nil, false, c.fail("invalid surrogate pair")
			}
		case c.sur == 1: // after a high surrogate: its pair must follow
			if b != '\\' {
				return nil, false, c.fail("invalid surrogate pair")
			}
			c.sur = 2
		case c.sur == 2:
			if b != 'u' {
				return nil, false, c.fail("invalid surrogate pair")
			}
			c.sur, c.hex, c.uval = 3, 4, 0
		case c.esc:
			c.esc = false
			switch b {
			case 'u':
				c.hex, c.uval = 4, 0
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
			default:
				return nil, false, c.fail("invalid escape \\%c", b)
			}
		case b == '\\':
			c.esc, c.special = true, true
		case b == '"':
			tok = c.buf[c.off : i+1]
			if c.special && !jsontext.Value(tok).IsValid() {
				return nil, false, c.fail("invalid string %.40q", tok)
			}
			return tok, true, nil
		case b < 0x20:
			return nil, false, c.fail("control character in string")
		case b >= utf8.RuneSelf:
			c.special, hi = true, true
		}
	}
	if hi || c.utf > 0 && c.utf < i-c.off {
		// Check the new bytes, less a rune the next delta may finish.
		from, end := c.off+max(c.utf, 1), i
		for k := 1; k < utf8.UTFMax && end-k >= from; k++ {
			if utf8.RuneStart(c.buf[end-k]) {
				if !utf8.FullRune(c.buf[end-k : end]) {
					end -= k
				}
				break
			}
		}
		if !utf8.Valid(c.buf[from:end]) {
			return nil, false, c.fail("invalid UTF-8 in string")
		}
		c.utf = end - c.off
	}
	c.scanned = i - c.off
	return nil, false, nil
}

// surrogate updates the surrogate state after a \u escape ended with
// c.uval, and reports false for an unpaired surrogate.
func (c *closer) surrogate() bool {
	u, inLow := c.uval, c.sur == 3
	c.sur = 0
	switch {
	case 0xD800 <= u && u < 0xDC00:
		c.sur = 1
		return !inLow
	case 0xDC00 <= u && u < 0xE000:
		return inLow
	}
	return !inLow
}

func hexVal(b byte) byte {
	if b > '9' {
		return b&^0x20 - 'A' + 10
	}
	return b - '0'
}

func isHex(b byte) bool {
	return '0' <= b && b <= '9' || 'a' <= b && b <= 'f' || 'A' <= b && b <= 'F'
}

func isNumberByte(b byte) bool {
	return '0' <= b && b <= '9' || b == '-' || b == '+' || b == '.' || b == 'e' || b == 'E'
}

// number scans a number token. One that touches the end of the buffer is
// incomplete: more digits may follow.
func (c *closer) number() (tok []byte, ok bool, err error) {
	i := c.off + c.scanned
	for i < len(c.buf) && isNumberByte(c.buf[i]) {
		i++
	}
	tok = c.buf[c.off:i]
	if i == len(c.buf) {
		// Cut off: refuse what no continuation can repair. Long tokens
		// wait for their end, which keeps this O(delta).
		if len(tok) <= 64 && !validNumber(tok, true) {
			return nil, false, c.fail("invalid number %.40q", tok)
		}
		c.scanned = i - c.off
		return nil, false, nil
	}
	if !validNumber(tok, false) {
		return nil, false, c.fail("invalid number %.40q", tok)
	}
	return tok, true, nil
}

// validNumber checks the JSON number grammar. With prefix it accepts any
// text some continuation completes: 1e, -, 0.
func validNumber(b []byte, prefix bool) bool {
	i := 0
	// digits consumes digits; it fails on none, unless the text ends there
	// and a prefix may.
	digits := func() bool {
		n := i
		for i < len(b) && '0' <= b[i] && b[i] <= '9' {
			i++
		}
		return i > n || prefix && i == len(b)
	}
	if i < len(b) && b[i] == '-' {
		i++
	}
	if i < len(b) && b[i] == '0' {
		i++
	} else if !digits() {
		return false
	}
	if i < len(b) && b[i] == '.' {
		i++
		if !digits() {
			return false
		}
	}
	if i < len(b) && (b[i] == 'e' || b[i] == 'E') {
		i++
		if i < len(b) && (b[i] == '+' || b[i] == '-') {
			i++
		}
		if !digits() {
			return false
		}
	}
	return i == len(b)
}

// literal scans true, false or null. A literal is complete as soon as it
// is spelled: no valid document continues it.
func (c *closer) literal() (tok []byte, ok bool, err error) {
	var want string
	switch c.buf[c.off] {
	case 't':
		want = "true"
	case 'f':
		want = "false"
	default:
		want = "null"
	}
	have := c.buf[c.off:min(len(c.buf), c.off+len(want))]
	if string(have) != want[:len(have)] {
		return nil, false, c.fail("invalid literal")
	}
	if len(have) < len(want) {
		return nil, false, nil
	}
	return have, true, nil
}

// setKey records the member name tok and resolves its schema.
func (c *closer) setKey(tok []byte) error {
	name := tok[1 : len(tok)-1]
	if c.special {
		var err error
		if c.name, err = jsontext.AppendUnquote(c.name[:0], tok); err != nil {
			return c.fail("invalid member name")
		}
		name = c.name
	}
	s := c.top().shape
	child, ok := s.member(name)
	if !ok {
		return c.fail("member %q is not in the schema", name)
	}
	c.key = append(c.key[:0], tok...)
	c.keyShape = child
	return nil
}
