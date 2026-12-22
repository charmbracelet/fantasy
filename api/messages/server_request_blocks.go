package messages

import (
	"encoding/base64"
	"math/bits"
	"strconv"
	"strings"
	"time"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/reqdec"
)

// blocks reads a content array block by block, so that a block the wire
// decoder refuses is reported at its index with a snippet of the block: the
// decoder's own error ("expected string, got number") names neither. A
// bare string is one text block and null is no content, as the wire decoder
// reads them.
func (d *requestDecoder) blocks(where string) Content {
	var c Content
	d.At = where
	if d.D.PeekKind() != '[' {
		d.ReadErr(c.UnmarshalJSONFrom(d.D))
		return c
	}
	_, err := d.D.ReadToken()
	d.ReadErr(err)
	for i := 0; d.Err == nil && d.D.PeekKind() != ']'; i++ {
		at := where + "[" + strconv.Itoa(i) + "]"
		start := d.D.InputOffset()
		var b ContentBlock
		if err := b.UnmarshalJSONFrom(d.D); err != nil {
			d.At = at
			d.Fail(at, "invalid content block: "+reqdec.WireMessage(err, API)+" in "+d.Snippet(start))
			return nil
		}
		c = append(c, b)
	}
	if d.Err == nil {
		_, err = d.D.ReadToken()
		d.ReadErr(err)
	}
	return c
}

func (d *requestDecoder) system(c Content) {
	var parts []fantasy.Part
	for i := range c {
		p, ok := d.part("system["+strconv.Itoa(i)+"]", fantasy.RoleUser, &c[i])
		if !ok {
			continue
		}
		if p.Kind != fantasy.PartText {
			d.Fail("system["+strconv.Itoa(i)+"]", "system blocks must be text")
			return
		}
		parts = append(parts, p)
	}
	d.req.System = parts
}

// parts maps the blocks of c for a message of role; blocks that carry
// nothing (empty text) are left out.
func (d *requestDecoder) parts(where string, role fantasy.Role, c Content) []fantasy.Part {
	var parts []fantasy.Part
	for i := range c {
		if p, ok := d.part(where+"["+strconv.Itoa(i)+"]", role, &c[i]); ok {
			parts = append(parts, p)
		}
	}
	return parts
}

// The members of the content block union, one bit each, by the block type
// they belong to. The wire decoder fills a member whatever the block's type
// says, and fantasy carries only the members of the block's own type, so one
// of another type would be dropped on the way back.
const (
	mText = 1 << iota
	mSource
	mTitle
	mThinking
	mSignature
	mData
	mID
	mName
	mInput
	mToolUseID
	mContent
	mIsError
)

// memberNames are the union members in bit order, for errors.
var memberNames = [...]string{"text", "source", "title", "thinking", "signature", "data", "id", "name", "input", "tool_use_id", "content", "is_error"}

// unionMembers is the set of union members b carries.
func unionMembers(b *ContentBlock) uint16 {
	p := uint16(0)
	if b.Text != "" {
		p |= mText
	}
	if b.Source != nil {
		p |= mSource
	}
	if b.Title != "" {
		p |= mTitle
	}
	if b.Thinking != "" {
		p |= mThinking
	}
	if b.Signature != "" {
		p |= mSignature
	}
	if b.Data != "" {
		p |= mData
	}
	if b.ID != "" {
		p |= mID
	}
	if b.Name != "" {
		p |= mName
	}
	if len(b.Input) > 0 {
		p |= mInput
	}
	if b.ToolUseID != "" {
		p |= mToolUseID
	}
	if len(b.Content) > 0 {
		p |= mContent
	}
	if b.IsError {
		p |= mIsError
	}
	return p
}

// ownMembers are the union members each modeled block type takes. A
// document's source and content are told apart by their bits, not the mask.
func ownMembers(typ string) uint16 {
	switch typ {
	case BlockText:
		return mText
	case BlockImage:
		return mSource
	case BlockDocument:
		return mSource | mTitle | mContent
	case BlockThinking:
		return mThinking | mSignature
	case BlockRedactedThinking:
		return mData
	case BlockToolUse:
		return mID | mName | mInput
	case BlockToolResult:
		return mToolUseID | mContent | mIsError
	}
	return 0
}

// strayMember names the first union member b carries that its type does not
// take, or "" when every one belongs to it.
func strayMember(b *ContentBlock, typ string) string {
	stray := unionMembers(b) &^ ownMembers(typ)
	if stray == 0 {
		return ""
	}
	return memberNames[bits.TrailingZeros16(stray)]
}

// straySourceMember names the first union member s carries that its source
// type does not take, or "" when every one belongs to it. A source is a
// union as a block is: url carries only url, base64 and text media_type and
// data. An unsupported type fails as a whole, not by its members.
func straySourceMember(s *Source) string {
	var own uint8
	switch s.Type {
	case "url":
		own = 4
	case "base64", "text":
		own = 1 | 2
	default:
		return ""
	}
	var have uint8
	if s.MediaType != "" {
		have |= 1
	}
	if s.Data != "" {
		have |= 2
	}
	if s.URL != "" {
		have |= 4
	}
	stray := have &^ own
	if stray == 0 {
		return ""
	}
	return [...]string{"media_type", "data", "url"}[bits.TrailingZeros8(stray)]
}

// part maps one content block of a message of role. ok is false for a block
// that carries nothing.
func (d *requestDecoder) part(where string, role fantasy.Role, b *ContentBlock) (fantasy.Part, bool) {
	d.At = where
	for name := range b.Extra {
		if name == "citations" && b.Type == BlockText {
			continue // output: a request never sends citations back
		}
		d.Fail(where+"."+name, b.Type+" block member "+name+" cannot be represented")
		return fantasy.Part{}, false
	}
	if b.Type == "" {
		d.Fail(where, "content block requires a type")
		return fantasy.Part{}, false
	}
	// A member of another block type would be dropped on the way back.
	if name := strayMember(b, b.Type); name != "" {
		d.Fail(where+"."+name, b.Type+" block member "+name+" belongs to a block of another type and cannot be represented")
		return fantasy.Part{}, false
	}
	// only enforces where the API accepts the block.
	only := func(roles ...fantasy.Role) bool {
		for _, r := range roles {
			if role == r {
				return true
			}
		}
		d.Fail(where+".type", "a "+b.Type+" block is not valid "+placeOf(role))
		return false
	}
	var p fantasy.Part
	switch b.Type {
	case BlockText:
		if b.Text != "" {
			return fantasy.Part{Kind: fantasy.PartText, Text: b.Text, Cache: d.cache(where, b.CacheControl)}, true
		}
	case BlockImage, BlockDocument:
		members := unionMembers(b)
		if b.Context != "" {
			d.Fail(where+".context", "a document context cannot be represented")
		} else if members&mSource != 0 && members&mContent != 0 {
			d.Fail(where+".content", "a document has a source or text content, not both")
		} else if only(fantasy.RoleUser, fantasy.RoleTool) {
			return fantasy.Part{Kind: fantasy.PartFile, File: d.file(where, b), Cache: d.cache(where, b.CacheControl)}, true
		}
	case BlockToolUse:
		if only(fantasy.RoleAssistant) {
			switch {
			case b.ID == "" || b.Name == "":
				d.Fail(where, "tool_use block requires an id and a name")
			case b.Input.Kind() != '{':
				d.Fail(where+".input", "tool_use input must be an object")
			default:
				p = fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: b.ID, Name: b.Name, Input: b.Input}}
			}
		}
	case BlockToolResult:
		if only(fantasy.RoleUser) && b.ToolUseID != "" {
			res := &fantasy.ToolResult{CallID: b.ToolUseID, IsError: b.IsError}
			res.Parts = d.parts(where+".content", fantasy.RoleTool, b.Content)
			p = fantasy.Part{Kind: fantasy.PartToolResult, ToolResult: res}
		} else if d.Err == nil {
			d.Fail(where+".tool_use_id", "tool_result block requires a tool_use_id")
		}
	case BlockThinking, BlockRedactedThinking:
		if only(fantasy.RoleAssistant) {
			r := new(fantasy.Reasoning)
			if b.Type == BlockRedactedThinking {
				r.Encrypted = []byte(b.Data)
				if b.Data == "" {
					d.Fail(where+".data", "redacted_thinking block requires data")
				}
			} else {
				// Unsigned thinking would be dropped by the converter, which
				// changes the history: reject it as the API does.
				r.Text, r.Signature = b.Thinking, []byte(b.Signature)
				if b.Signature == "" {
					d.Fail(where+".signature", "a thinking block needs its signature to be replayed")
				}
			}
			p = fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: r}
		}
	default:
		// A type this package does not model replays verbatim, from an
		// assistant message. Inside a tool result it is legal, but the
		// client converter drops provider blocks there, so it cannot be
		// forwarded; elsewhere it is not valid at all.
		if role == fantasy.RoleTool {
			d.Fail(where, "a "+b.Type+" block at "+where+" cannot be carried by fantasy and is not forwarded")
			return fantasy.Part{}, false
		}
		if !only(fantasy.RoleAssistant) {
			return fantasy.Part{}, false
		}
		return fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Type: b.Type, Data: b.Raw}}, true
	}
	if d.Err != nil || p.Kind == 0 {
		return fantasy.Part{}, false // a failed block, or empty text
	}
	p.Cache = d.cache(where, b.CacheControl)
	return p, true
}

// file maps an image or document source. The wire has no media type for a
// fetched file: image/* and application/pdf are what the API fetches, and
// each maps back to its block.
func (d *requestDecoder) file(where string, b *ContentBlock) *fantasy.File {
	s := b.Source
	if s == nil {
		return d.textDocument(where, b)
	}
	for name := range s.Extra {
		d.Fail(where+".source."+name, "source member "+name+" cannot be represented")
		return nil
	}
	// A member of another source type would be dropped on the way back.
	if name := straySourceMember(s); name != "" {
		d.Fail(where+".source."+name, s.Type+" source member "+name+" belongs to a source of another type and cannot be represented")
		return nil
	}
	switch {
	case s.Type == "url" && s.URL != "":
		if b.Type == BlockImage {
			return &fantasy.File{MediaType: "image/*", URL: s.URL}
		}
		return &fantasy.File{MediaType: "application/pdf", URL: s.URL, Name: b.Title}
	case (s.Type == "base64" || s.Type == "text") && s.MediaType != "": // empty data is an empty file
		data := []byte(s.Data)
		if s.Type == "base64" {
			var err error
			if data, err = base64.StdEncoding.DecodeString(s.Data); err != nil {
				d.Fail(where+".source.data", "source data is not valid base64")
				return nil
			}
		}
		return &fantasy.File{MediaType: s.MediaType, Data: data, Name: b.Title}
	}
	d.Fail(where+".source", "unsupported "+b.Type+" source")
	return nil
}

// textDocument maps a document that holds text blocks instead of a source,
// the older text document shape, to one text/plain file: the client sends
// it back as a text source, which means the same to the model.
func (d *requestDecoder) textDocument(where string, b *ContentBlock) *fantasy.File {
	if b.Type != BlockDocument || len(b.Content) == 0 {
		d.Fail(where+".source", b.Type+" block requires a source")
		return nil
	}
	var text []string
	for i := range b.Content {
		c := &b.Content[i]
		if c.Type != BlockText || len(c.Extra) > 0 || c.CacheControl != nil || strayMember(c, c.Type) != "" {
			d.Fail(where+".content["+strconv.Itoa(i)+"]", "document content must hold plain text blocks")
			return nil
		}
		text = append(text, c.Text)
	}
	return &fantasy.File{MediaType: "text/plain", Data: []byte(strings.Join(text, "\n")), Name: b.Title}
}

// cache maps a cache_control object. An absent ttl is the API default, which
// a zero TTL means.
func (d *requestDecoder) cache(where string, c *CacheControl) *fantasy.CacheHint {
	if c == nil {
		return nil
	}
	d.At = where + ".cache_control"
	switch {
	case c.Type != "ephemeral":
		d.Fail(d.At+".type", "unsupported cache_control type "+c.Type)
	case c.TTL == "":
		return new(fantasy.CacheHint)
	case c.TTL == "5m":
		return &fantasy.CacheHint{TTL: 5 * time.Minute}
	case c.TTL == "1h":
		return &fantasy.CacheHint{TTL: time.Hour}
	default:
		d.Fail(d.At+".ttl", "unsupported cache_control ttl "+c.TTL)
	}
	return nil
}

// placeOf names where a block of a message of role sits, for errors.
func placeOf(role fantasy.Role) string {
	if role == fantasy.RoleTool {
		return "inside a tool_result"
	}
	return "in a " + role.String() + " message"
}
