// Package jsonrepair fixes tool-call arguments that are almost a JSON
// object. It is opt-in and conservative: it repairs only damage that has a
// single reading and refuses everything else rather than guess.
//
// Repaired: code fences and other prose around one object, trailing
// commas, single-quoted strings and keys, unquoted identifier keys,
// True/False/None/undefined, raw control characters and invalid escapes
// (like \d) inside strings, // and /* */ comments, an object encoded as a
// JSON string, and a leading byte order mark.
//
// Refused: truncated input (it is never closed), more than one top-level
// value, anything that is not an object, NaN and Infinity, \' inside a
// double-quoted string, a string mixing an invalid escape with \b, \f,
// \n, \r or \t (in "C:\temp\dir" the \t is not a tab), unquoted string
// values, and missing commas or colons. Numbers and valid string escapes
// are copied byte for byte, and a valid object comes back unchanged.
package jsonrepair

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"strings"

	"charm.land/fantasy/v2"
)

// maxDepth matches jsontext's nesting limit, so deep junk fails fast.
const maxDepth = 10000

// Tool repairs a call whose arguments did not parse (call.Invalid, Input
// holding the raw text as a JSON string) or that arrived as an object
// encoded in a JSON string. It has the shape of the agent's Repair hook:
//
//	agent.Agent{Repair: jsonrepair.Tool}
//
// On success the returned call has Input set to the repaired object and
// Invalid cleared; otherwise it returns call unchanged and false.
func Tool(_ context.Context, call fantasy.ToolCall, _ error) (fantasy.ToolCall, bool) {
	in := bytes.TrimSpace(call.Input)
	if !call.Invalid && (len(in) == 0 || in[0] != '"') {
		return call, false // a valid object (or array, number) is not ours to change
	}
	if call.Invalid && len(in) > 0 && in[0] == '"' {
		// Adapters store unparseable arguments as a JSON string of the raw
		// text; unwrap that one layer and let Repair read the arguments.
		s, err := jsontext.AppendUnquote(nil, in)
		if err != nil {
			return call, false
		}
		in = s
	}
	out, ok := Repair(in) // a valid string is only unwrapped if it holds an object
	if !ok {
		return call, false
	}
	call.Input = jsontext.Value(out)
	call.Invalid = false
	return call, true
}

// Repair returns raw as a JSON object, or false when raw is not one and
// cannot be repaired without guessing. A valid object is returned as is
// (the same slice); a repaired one is newly allocated.
func Repair(raw []byte) ([]byte, bool) {
	if isObject(raw) {
		return raw, true
	}
	text := trim(raw)
	if len(text) > 0 && text[0] == '"' {
		// Double-encoded: the string's contents must start an object, and
		// then go through extract like any other text (no prose is
		// accepted inside the string).
		s, err := jsontext.AppendUnquote(nil, text)
		if err != nil {
			return nil, false
		}
		text = trim(s)
		if len(text) == 0 || text[0] != '{' {
			return nil, false
		}
	}
	return extract(text)
}

func isObject(b []byte) bool {
	v := jsontext.Value(b)
	return v.Kind() == '{' && v.IsValid()
}

func trim(b []byte) []byte {
	b = bytes.TrimPrefix(bytes.TrimLeft(b, ws), []byte("\uFEFF"))
	return bytes.Trim(b, ws)
}

// extract rewrites the one object in text, allowing prose (a code fence,
// "Arguments:", a function name) around it but nothing that could be more
// JSON.
func extract(text []byte) ([]byte, bool) {
	start := bytes.IndexByte(text, '{')
	if start < 0 || !leadingProse(text[:start]) {
		return nil, false
	}
	p := parser{in: text, i: start, out: make([]byte, 0, len(text)-start+16)}
	if !p.object(1) || !trailingProse(text[p.i:]) {
		return nil, false
	}
	if !jsontext.Value(p.out).IsValid() {
		return nil, false // duplicate names, bad UTF-8, bad numbers
	}
	return p.out, true
}

const ws = " \t\r\n"

// leadingProse reports whether b, the text before the object, is prose
// rather than JSON or members missing their braces ("a: 1, b: {").
func leadingProse(b []byte) bool {
	b = bytes.TrimRight(b, ws)
	if bytes.ContainsAny(b, `[]{}"`) || bytes.HasSuffix(b, []byte(",")) || isScalar(lastWord(b)) {
		return false
	}
	if before, ok := bytes.CutSuffix(b, []byte(":")); ok {
		// A word opening its line ("path: {") is a key; one after other
		// words ("Here are the arguments: {") is prose.
		before = bytes.TrimRight(before, " \t")
		w := lastWord(before)
		rest := bytes.TrimRight(before[:len(before)-len(w)], " \t")
		if len(w) == 0 || len(rest) == 0 || strings.IndexByte(",\n\r", rest[len(rest)-1]) >= 0 {
			return false
		}
	}
	return true
}

// trailingProse reports whether b, the text after the object, is prose
// rather than another value or member.
func trailingProse(b []byte) bool {
	b = bytes.TrimLeft(b, ws)
	if bytes.ContainsAny(b, `[]{}"`) || len(b) > 0 && strings.IndexByte(`',:-+.`, b[0]) >= 0 {
		return false
	}
	n := 0
	for n < len(b) && isIdent(b[n]) {
		n++
	}
	// "b: 2" after the object is a stray member.
	return !isScalar(b[:n]) && !(n > 0 && bytes.HasPrefix(bytes.TrimLeft(b[n:], " \t"), []byte(":")))
}

func lastWord(b []byte) []byte {
	n := len(b)
	for n > 0 && isIdent(b[n-1]) {
		n--
	}
	return b[n:]
}

// parser copies JSON through to out, rewriting what it repairs. It never
// adds a value or a closing bracket that is not in the input.
type parser struct {
	in, out []byte
	i       int
}

// space copies whitespace and drops comments; false means an unterminated
// block comment.
func (p *parser) space() bool {
	for p.i < len(p.in) {
		switch c := p.in[p.i]; c {
		case ' ', '\t', '\n', '\r':
			p.out = append(p.out, c)
			p.i++
		case '/':
			if p.i+1 >= len(p.in) {
				return true
			}
			switch p.in[p.i+1] {
			case '/':
				end := bytes.IndexByte(p.in[p.i:], '\n')
				if end < 0 {
					p.i = len(p.in)
					return true
				}
				p.i += end
			case '*':
				end := bytes.Index(p.in[p.i+2:], []byte("*/"))
				if end < 0 {
					return false
				}
				p.i += 2 + end + 2
			default:
				return true
			}
		default:
			return true
		}
	}
	return true
}

func (p *parser) peek() byte {
	if p.i < len(p.in) {
		return p.in[p.i]
	}
	return 0
}

func (p *parser) value(depth int) bool {
	if depth > maxDepth {
		return false
	}
	switch c := p.peek(); {
	case c == '{':
		return p.object(depth + 1)
	case c == '[':
		return p.array(depth + 1)
	case c == '"' || c == '\'':
		return p.str()
	case c == '-' || isDigit(c):
		return p.number()
	case isIdentStart(c):
		return p.literal()
	}
	return false
}

// object parses { members } at p.i, dropping one trailing comma.
func (p *parser) object(depth int) bool {
	return p.list(depth, '{', '}', func() bool {
		if !p.key() || !p.space() || p.peek() != ':' {
			return false
		}
		p.out = append(p.out, ':')
		p.i++
		return p.space() && p.value(depth)
	})
}

func (p *parser) array(depth int) bool {
	return p.list(depth, '[', ']', func() bool { return p.value(depth) })
}

func (p *parser) list(depth int, open, close byte, elem func() bool) bool {
	if depth > maxDepth {
		return false
	}
	p.out = append(p.out, open)
	p.i++
	comma := -1 // position in out of a comma not yet followed by an element
	for first := true; ; first = false {
		if !p.space() {
			return false
		}
		switch p.peek() {
		case close:
			if comma >= 0 {
				p.out = append(p.out[:comma], p.out[comma+1:]...)
			}
			p.out = append(p.out, close)
			p.i++
			return true
		case ',', 0:
			return false // leading or doubled comma, or truncated
		}
		if !first && comma < 0 {
			return false // missing comma
		}
		if !elem() || !p.space() {
			return false
		}
		comma = -1
		if p.peek() == ',' {
			comma = len(p.out)
			p.out = append(p.out, ',')
			p.i++
		}
	}
}

func (p *parser) key() bool {
	switch c := p.peek(); {
	case c == '"' || c == '\'':
		return p.str()
	case isIdentStart(c):
		start := p.i
		for p.i < len(p.in) && isIdent(p.in[p.i]) {
			p.i++
		}
		p.out = append(p.out, '"')
		p.out = append(p.out, p.in[start:p.i]...)
		p.out = append(p.out, '"')
		return true
	}
	return false
}

// str rewrites a single- or double-quoted string as a JSON string.
func (p *parser) str() bool {
	q := p.in[p.i]
	p.i++
	p.out = append(p.out, '"')
	// A backslash that is content (\d) says the string is a regex or a
	// path, where \b or \t is likely content too: with both, refuse.
	content, control := false, false
	for p.i < len(p.in) {
		// Copy the run of ordinary bytes in one append.
		j := p.i
		for j < len(p.in) && p.in[j] != q && p.in[j] != '"' && p.in[j] != '\\' && p.in[j] >= 0x20 {
			j++
		}
		p.out = append(p.out, p.in[p.i:j]...)
		if p.i = j; j == len(p.in) {
			break
		}
		c := p.in[p.i]
		switch {
		case c == q:
			p.out = append(p.out, '"')
			p.i++
			return !content || !control
		case c == '"': // inside a single-quoted string
			p.out = append(p.out, '\\', '"')
		case c == '\\':
			if p.i+1 >= len(p.in) {
				return false
			}
			switch e := p.in[p.i+1]; e {
			case 'b', 'f', 'n', 'r', 't':
				control = true
				fallthrough
			case '"', '\\', '/':
				p.out = append(p.out, c, e)
				p.i++
			case 'u':
				if p.i+6 > len(p.in) || !isHex4(p.in[p.i+2:p.i+6]) {
					content = true
					p.out = append(p.out, '\\', '\\')
					break
				}
				p.out = append(p.out, p.in[p.i:p.i+6]...)
				p.i += 5
			case '\'':
				if q != '\'' {
					return false // JS escape or literal backslash: can't tell
				}
				p.out = append(p.out, '\'')
				p.i++
			default:
				// \d in a regex, C:\path: the backslash is content.
				content = true
				p.out = append(p.out, '\\', '\\')
			}
		case c < 0x20:
			p.out = appendControl(p.out, c)
		}
		p.i++
	}
	return false
}

func appendControl(out []byte, c byte) []byte {
	switch c {
	case '\n':
		return append(out, '\\', 'n')
	case '\r':
		return append(out, '\\', 'r')
	case '\t':
		return append(out, '\\', 't')
	case '\b':
		return append(out, '\\', 'b')
	case '\f':
		return append(out, '\\', 'f')
	}
	const hex = "0123456789abcdef"
	return append(out, '\\', 'u', '0', '0', hex[c>>4], hex[c&0xf])
}

// number copies the literal verbatim; the final validation rejects
// anything that is not a JSON number.
func (p *parser) number() bool {
	start := p.i
	for p.i < len(p.in) {
		switch p.in[p.i] {
		case '0', '1', '2', '3', '4', '5', '6', '7', '8', '9', '-', '+', '.', 'e', 'E':
			p.i++
			continue
		}
		break
	}
	p.out = append(p.out, p.in[start:p.i]...)
	return true
}

func (p *parser) literal() bool {
	start := p.i
	for p.i < len(p.in) && isIdent(p.in[p.i]) {
		p.i++
	}
	var lit string
	switch string(p.in[start:p.i]) {
	case "true", "True":
		lit = "true"
	case "false", "False":
		lit = "false"
	case "null", "None", "undefined":
		lit = "null"
	default:
		return false // NaN, Infinity, or an unquoted string
	}
	p.out = append(p.out, lit...)
	return true
}

// isScalar reports whether word next to the object reads as another
// top-level value rather than prose.
func isScalar(word []byte) bool {
	if len(word) == 0 {
		return false
	}
	switch string(word) {
	case "true", "false", "null", "True", "False", "None", "undefined", "NaN", "Infinity":
		return true
	}
	return isDigit(word[0])
}

func isDigit(c byte) bool { return '0' <= c && c <= '9' }

func isIdentStart(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || c == '_' || c == '$'
}

func isIdent(c byte) bool { return isIdentStart(c) || isDigit(c) }

func isHex4(b []byte) bool {
	for _, c := range b {
		if !isDigit(c) && !('a' <= c && c <= 'f') && !('A' <= c && c <= 'F') {
			return false
		}
	}
	return true
}
