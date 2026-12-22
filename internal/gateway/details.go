// Package gateway holds what OpenRouter and Vercel AI Gateway share on top
// of chat completions: the reasoning_details codec, its replay, Anthropic
// cache hints, and the hooks that wire them into a chatcompletions.Client.
//
// A reasoning_details element maps onto fantasy.Reasoning as:
//
//	reasoning.text      Text = text, Signature = signature (Anthropic)
//	reasoning.summary   Text = summary (OpenAI, xAI)
//	reasoning.encrypted Encrypted = data
//
// Any element's id (Responses item id, Gemini tool call id) goes to ID,
// and Producer = ProducerOf(gateway+"/"+format, model), so a block goes
// back only through the same gateway, in its own format, to the model that
// made it. Consecutive elements of one producer form one part; an element
// with a signature or data ends it.
package gateway

import (
	"encoding/json/jsontext"
	"errors"
	"math/bits"
	"strconv"
	"unicode/utf8"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/internal/jsonw"
)

// Detail types.
const (
	TypeText      = "reasoning.text"
	TypeSummary   = "reasoning.summary"
	TypeEncrypted = "reasoning.encrypted"
)

// Formats the gateways send; others pass through as they come.
const (
	FormatAnthropic = "anthropic-claude-v1"
	FormatOpenAI    = "openai-responses-v1"
	FormatXAI       = "xai-responses-v1"
	FormatGemini    = "google-gemini-v1"
	FormatUnknown   = "unknown"
)

// names are interned so steady streams allocate no type or format strings.
var names = [...]string{TypeText, TypeSummary, TypeEncrypted, FormatAnthropic, FormatOpenAI, FormatXAI, FormatGemini, FormatUnknown}

// Detail is one reasoning_details element.
type Detail struct {
	Type      string `json:"type,omitzero"`
	Format    string `json:"format,omitzero"`
	ID        string `json:"id,omitzero"`
	Text      string `json:"text,omitzero"`
	Summary   string `json:"summary,omitzero"`
	Data      string `json:"data,omitzero"`
	Signature string `json:"signature,omitzero"`
	Index     int    `json:"index"`
}

var errDetails = errors.New("gateway: reasoning_details is not an array of objects")

// Decoder turns the reasoning_details of one stream's deltas into
// chatcompletions.Delta.ReasoningParts. Its Member method is the stream's
// chatcompletions.MemberFunc.
type Decoder struct {
	gateway, model string

	scratch []byte
	details []Detail

	format, producer string // last producer, cached
	// The open reasoning part, as the stream splits them: its item id, ""
	// until an element names one, and the index of its last summary, -1 if
	// none.
	id      string
	summary int
}

// NewDecoder returns a decoder for gateway ("openrouter", "vercel") and the
// requested model.
func NewDecoder(gateway, model string) *Decoder {
	return &Decoder{gateway: gateway, model: model, summary: -1}
}

// Member decodes a delta's reasoning_details; other members are ignored.
func (d *Decoder) Member(in any, name, value []byte) error {
	dl, ok := in.(*chatcompletions.Delta)
	if !ok || string(name) != "reasoning_details" {
		return nil
	}
	var err error
	if d.details, err = d.parse(value, d.details[:0], thinking(dl)); err != nil {
		return err
	}
	for i := range d.details {
		if r := d.piece(&d.details[i]); r.Text != "" || len(r.Signature)+len(r.Encrypted) > 0 {
			dl.ReasoningParts = append(dl.ReasoningParts, r)
		}
	}
	return nil
}

// thinking returns a delta's plain reasoning text, whichever field
// carried it.
func thinking(dl *chatcompletions.Delta) string {
	switch {
	case dl.ReasoningContent != "":
		return dl.ReasoningContent
	case dl.Reasoning != "":
		return dl.Reasoning
	}
	return dl.ReasoningText
}

// piece maps one element; see the package doc.
func (d *Decoder) piece(det *Detail) fantasy.Reasoning {
	prev := d.producer
	r := fantasy.Reasoning{Producer: d.producerOf(det.Format), ID: det.ID}
	if r.Producer != prev || r.ID != "" && d.id != "" && r.ID != d.id {
		d.id, d.summary = "", -1 // another part
	}
	if r.ID != "" {
		d.id = r.ID
	}
	switch det.Type {
	case TypeEncrypted:
		if det.Data != "" {
			r.Encrypted = []byte(det.Data)
		}
		d.id, d.summary = "", -1 // the payload ends the part
	case TypeSummary:
		r.Text = det.Summary
		// Responses summaries are paragraphs of one item, joined.
		if d.summary >= 0 && det.Index != d.summary && r.Text != "" {
			r.Text = "\n\n" + r.Text
		}
		d.summary = det.Index
	default:
		r.Text = det.Text
		if det.Signature != "" {
			r.Signature = []byte(det.Signature)
			d.id, d.summary = "", -1 // as does a signature
		}
	}
	return r
}

func (d *Decoder) producerOf(format string) string {
	if format == "" {
		format = FormatUnknown
	}
	if format != d.format || d.producer == "" {
		d.format, d.producer = format, Producer(d.gateway, format, d.model)
	}
	return d.producer
}

// Parse appends the elements of the reasoning_details array value to dst.
// reuse is a string the caller already holds (the delta's reasoning
// text); an equal text or summary shares it instead of allocating. null
// gives no elements; unknown members are skipped; a wrong-typed member
// reads as zero. It accepts what encoding/json/v2 accepts.
func (d *Decoder) Parse(value []byte, dst []Detail, reuse string) ([]Detail, error) {
	if !jsontext.Value(value).IsValid() {
		return dst, errDetails
	}
	return d.parse(value, dst, reuse)
}

// parse is Parse for a value already known to be one valid JSON value, as
// MemberFunc values are, so it lexes without checking syntax.
func (d *Decoder) parse(value []byte, dst []Detail, reuse string) ([]Detail, error) {
	l := lexer{b: value}
	switch l.peek() {
	case 'n':
		return dst, nil
	case '[':
	default:
		return dst, errDetails
	}
	for ok := l.enter(']'); ok; ok = l.more() {
		switch l.peek() {
		case 'n':
			l.skip()
			dst = append(dst, Detail{}) // as reflective decoding reads it
			continue
		case '{':
		default:
			return dst, errDetails
		}
		var det Detail
		for ok := l.enter('}'); ok; ok = l.more() {
			k, kflags := l.key()
			d.field(&l, &det, k, kflags, reuse)
		}
		dst = append(dst, det)
	}
	return dst, nil
}

func (d *Decoder) field(l *lexer, det *Detail, k []byte, kflags int, reuse string) {
	if kflags&strEscaped != 0 {
		k = d.unquote(k)
	} else {
		k = k[1 : len(k)-1]
	}
	var dst *string
	switch string(k) {
	case "type":
		dst = &det.Type
	case "format":
		dst = &det.Format
	case "id":
		dst = &det.ID
	case "text":
		dst = &det.Text
	case "summary":
		dst = &det.Summary
	case "data":
		dst = &det.Data
	case "signature":
		dst = &det.Signature
	case "index":
		det.Index = index(l.skip())
		return
	default:
		l.skip()
		return
	}
	if l.peek() != '"' {
		l.skip()
		*dst = ""
		return
	}
	v, flags := l.str()
	b := v[1 : len(v)-1]
	if flags&strEscaped != 0 || flags&strHigh != 0 && !utf8.Valid(b) {
		b = d.unquote(v)
	}
	*dst = d.intern(b, reuse)
}

// index reads an index as encoding/json reads an int: anything but an
// integer in range is 0. Indexes are small, so plain digits skip ParseInt.
func index(v []byte) int {
	if len(v) > 0 && len(v) < 10 {
		n := 0
		for _, c := range v {
			if c < '0' || c > '9' {
				goto slow
			}
			n = n*10 + int(c-'0')
		}
		return n
	}
slow:
	if n, err := strconv.ParseInt(string(v), 10, 64); err == nil && n == int64(int(n)) {
		return int(n)
	}
	return 0
}

// unquote unescapes a quoted string into scratch, replacing invalid UTF-8
// and lone surrogates with U+FFFD as jsontext does.
func (d *Decoder) unquote(q []byte) []byte {
	if !utf8.Valid(q) {
		fixed := make([]byte, 0, len(q)+8)
		for len(q) > 0 {
			r, n := utf8.DecodeRune(q)
			if r == utf8.RuneError && n == 1 {
				fixed = utf8.AppendRune(fixed, utf8.RuneError)
			} else {
				fixed = append(fixed, q[:n]...)
			}
			q = q[n:]
		}
		q = fixed
	}
	d.scratch, _ = jsontext.AppendUnquote(d.scratch[:0], q)
	return d.scratch
}

// lexer walks one valid JSON value. It trusts the syntax but never reads
// out of bounds.
type lexer struct {
	b []byte
	i int
}

func (l *lexer) peek() byte {
	for l.i < len(l.b) {
		switch c := l.b[l.i]; c {
		case ' ', '\t', '\n', '\r':
			l.i++
		default:
			return c
		}
	}
	return 0
}

// enter consumes the opening bracket and reports whether the container
// has a first item.
func (l *lexer) enter(close byte) bool {
	l.i++
	if l.peek() == close {
		l.i++
		return false
	}
	return true
}

// more consumes a comma (true) or the closing bracket (false).
func (l *lexer) more() bool {
	c := l.peek()
	l.i++
	return c == ','
}

// key reads a member name, quoted, and its colon.
func (l *lexer) key() ([]byte, int) {
	l.peek()
	k, flags := l.str()
	l.peek()
	l.i++
	return k, flags
}

// String flags from str.
const (
	strEscaped = 1 << iota // contains a backslash escape
	strHigh                // contains bytes >= 0x80
)

// str reads a string, quotes included, and reports whether it holds
// escapes or non-ASCII bytes, so callers skip rescanning plain ones. Plain
// runs go 8 bytes at a time: the values are mostly reasoning text.
func (l *lexer) str() ([]byte, int) {
	b := l.b
	start := l.i
	flags := 0
	for j := start + 1; j < len(b); {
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
			l.i = j + 1
			return b[start:l.i], flags
		case c == '\\':
			flags |= strEscaped
			j += 2
		case c >= utf8.RuneSelf:
			flags |= strHigh
			j++
		default:
			j++
		}
	}
	l.i = len(b)
	return b[start:], flags
}

func load8(b []byte) uint64 {
	_ = b[7]
	return uint64(b[0]) | uint64(b[1])<<8 | uint64(b[2])<<16 | uint64(b[3])<<24 |
		uint64(b[4])<<32 | uint64(b[5])<<40 | uint64(b[6])<<48 | uint64(b[7])<<56
}

// skip consumes one value and returns its bytes.
func (l *lexer) skip() []byte {
	c := l.peek()
	start := l.i
	switch c {
	case '"':
		v, _ := l.str()
		return v
	case '{', '[':
		depth := 0
		for l.i < len(l.b) {
			switch l.b[l.i] {
			case '"':
				l.str()
				continue
			case '{', '[':
				depth++
			case '}', ']':
				if depth--; depth == 0 {
					l.i++
					return l.b[start:l.i]
				}
			}
			l.i++
		}
	default:
		// A number or literal runs to a delimiter.
	scalar:
		for ; l.i < len(l.b); l.i++ {
			switch l.b[l.i] {
			case ',', ']', '}', ' ', '\t', '\n', '\r':
				break scalar
			}
		}
	}
	return l.b[start:l.i]
}

func (d *Decoder) intern(b []byte, reuse string) string {
	switch {
	case len(b) == 0:
		return ""
	case string(b) == reuse:
		return reuse
	case string(b) == d.format:
		return d.format
	}
	for _, n := range names {
		if string(b) == n {
			return n
		}
	}
	return string(b)
}
