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
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/chatcompletions"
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
	summary          int    // index of the last summary, -1 if none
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
	r := fantasy.Reasoning{Producer: d.producerOf(det.Format), ID: det.ID}
	switch det.Type {
	case TypeEncrypted:
		if det.Data != "" {
			r.Encrypted = []byte(det.Data)
		}
		d.summary = -1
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
		}
	}
	return r
}

func (d *Decoder) producerOf(format string) string {
	if format == "" {
		format = FormatUnknown
	}
	if format != d.format || d.producer == "" {
		safe := format
		if strings.ContainsAny(format, ":#") {
			// They delimit the Producer's parts.
			b := []byte(format)
			for i, c := range b {
				if c == ':' || c == '#' {
					b[i] = '_'
				}
			}
			safe = string(b)
		}
		d.format, d.producer = format, fantasy.ProducerOf(d.gateway+"/"+safe, d.model)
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
			d.field(&l, &det, l.key(), reuse)
		}
		dst = append(dst, det)
	}
	return dst, nil
}

func (d *Decoder) field(l *lexer, det *Detail, k []byte, reuse string) {
	if bytes.IndexByte(k, '\\') >= 0 {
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
		v := l.skip()
		if n, err := strconv.ParseInt(string(v), 10, 64); err == nil && n == int64(int(n)) {
			det.Index = int(n)
		} else {
			det.Index = 0
		}
		return
	default:
		l.skip()
		return
	}
	v := l.skip()
	if len(v) == 0 || v[0] != '"' {
		*dst = ""
		return
	}
	b := v[1 : len(v)-1]
	if bytes.IndexByte(b, '\\') >= 0 || !utf8.Valid(b) {
		b = d.unquote(v)
	}
	*dst = d.intern(b, reuse)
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
func (l *lexer) key() []byte {
	l.peek()
	k := l.str()
	l.peek()
	l.i++
	return k
}

func (l *lexer) str() []byte {
	start := l.i
	for l.i++; l.i < len(l.b); l.i++ {
		switch l.b[l.i] {
		case '\\':
			l.i++
		case '"':
			l.i++
			return l.b[start:l.i]
		}
	}
	return l.b[start:]
}

// skip consumes one value and returns its bytes.
func (l *lexer) skip() []byte {
	c := l.peek()
	start := l.i
	switch c {
	case '"':
		return l.str()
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
		for l.i < len(l.b) && !strings.ContainsRune(",]} \t\n\r", rune(l.b[l.i])) {
			l.i++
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
