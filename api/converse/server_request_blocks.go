package converse

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"io"
	"strings"
	"time"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonr"
)

// The content block union, one bit per member, to refuse a block that
// holds more than one: fantasy carries each as one part.
const (
	mText = 1 << iota
	mImage
	mDocument
	mToolUse
	mToolResult
	mReasoning
	mCachePoint
)

// blockKind says what a content block decoded to.
type blockKind uint8

const (
	bNothing blockKind = iota // carries nothing: an empty text block
	bPart                     // one fantasy part
	bCache                    // a cachePoint marking the block before it
)

// null steps over a JSON null, an absent member; it reports whether it saw
// one.
func (d *requestDecoder) null() bool {
	if d.d.PeekKind() != 'n' {
		return false
	}
	d.skip()
	return true
}

// messages decodes the messages array.
func (d *requestDecoder) messages() {
	if !d.array("messages") {
		return
	}
	for i := 0; d.err == nil && d.d.PeekKind() != ']'; i++ {
		if d.d.PeekKind() == 0 {
			if d.lastBlock != "" {
				d.at = d.lastBlock
				d.fail(d.lastBlock, "invalid JSON: truncated messages array in "+d.snippet(d.lastStart))
			} else {
				d.at = index("messages", i)
				d.fail(d.at, "invalid JSON: truncated messages array")
			}
			break
		}
		d.message(index("messages", i))
	}
	if d.err == nil {
		if _, err := d.d.ReadToken(); err != nil {
			d.readErr(err)
		}
	}
}

// message decodes one message in place from the wire, like the messages
// codec's blocks: a block is read from the client's own bytes, so a
// malformed one is reported at its index with a snippet instead of the raw
// decoder's path. Role and content may come in either order; blocks read
// before the role are mapped once the role is known.
func (d *requestDecoder) message(where string) {
	d.at = where
	if d.d.PeekKind() != '{' {
		d.fail(where, "message must be an object")
		d.skip()
		return
	}
	var (
		role       fantasy.Role
		content    []jsontext.Value
		hasContent bool
		parts      []fantasy.Part
		marked     = -1
		onFly      bool
		names      nameSet
	)
	decode := func(at string, v jsontext.Value) {
		p, kind := d.block(at, role, v)
		if d.err != nil {
			return
		}
		switch kind {
		case bCache:
			if marked < 0 {
				d.fail(at, "a cachePoint must follow the block it marks")
				return
			}
			parts[marked].Cache = p.Cache
			marked = -1 // a second cachePoint would have no block to mark
		case bPart:
			parts = append(parts, p)
			marked = len(parts) - 1
		default:
			marked = -1 // nothing to mark: the block before a cachePoint
		}
	}
	err := jsonr.Object(d.d, &d.s, API, func(name []byte) error {
		member := string(name)
		d.at = where + "." + member
		if names.seen(member) {
			d.err = invalid(d.at, "member "+member+" appears twice")
			return d.err
		}
		switch member {
		case "role":
			switch r := d.str(); r {
			case RoleUser:
				role = fantasy.RoleUser
			case RoleAssistant:
				role = fantasy.RoleAssistant
			default:
				d.fail(d.at, "unknown message role "+r)
			}
		case "content":
			hasContent = true
			if d.null() {
				return nil
			}
			if d.d.PeekKind() != '[' {
				d.fail(d.at, d.at+" must be an array")
				d.skip()
				return nil
			}
			if _, err := d.d.ReadToken(); err != nil {
				d.readErr(err)
				return d.err
			}
			base := where + ".content"
			onFly = role != 0
			for i := 0; d.err == nil && d.d.PeekKind() != ']'; i++ {
				at := index(base, i)
				v := d.rawAt(at)
				if d.err != nil {
					return d.err
				}
				if onFly {
					decode(at, v)
					if d.err != nil {
						return d.err
					}
				} else {
					content = append(content, v)
				}
			}
			if d.err == nil {
				if _, err := d.d.ReadToken(); err != nil {
					d.readErr(err)
				}
			}
		default:
			d.fail(d.at, "message member "+member+" cannot be represented")
		}
		if d.err != nil {
			return d.err
		}
		return nil
	})
	if err != nil && d.err == nil {
		if (errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)) && d.lastBlock != "" {
			d.at = d.lastBlock
			d.fail(d.lastBlock, "invalid JSON: truncated message in "+d.snippet(d.lastStart))
		} else {
			d.readErr(err)
		}
	}
	if d.err != nil {
		return
	}
	switch {
	case role == 0:
		d.fail(where+".role", "message requires a role of user or assistant")
		return
	case !hasContent || !onFly && len(content) == 0:
		d.fail(where+".content", "message requires a content array with a block")
		return
	}
	if !onFly {
		parts = d.parts(where+".content", role, content, false)
		if d.err != nil {
			return
		}
	}
	if len(parts) == 0 {
		d.fail(where+".content", "message requires content that carries something")
		return
	}
	d.req.Messages = append(d.req.Messages, fantasy.Message{Role: role, Parts: parts})
}

// system decodes the system array into Request.System; its blocks are text
// and cachePoints only.
func (d *requestDecoder) system() {
	if !d.array("system") {
		return
	}
	var blocks []jsontext.Value
	for d.err == nil && d.d.PeekKind() != ']' {
		if v := d.rawAt(index("system", len(blocks))); d.err == nil {
			blocks = append(blocks, v)
		}
	}
	if d.err == nil {
		if _, err := d.d.ReadToken(); err != nil {
			d.readErr(err)
		}
	}
	if d.err == nil {
		d.req.System = d.parts("system", fantasy.RoleUser, blocks, true)
	}
}

// parts maps the blocks of content for a message of role. A cachePoint
// marks the block right before it, as a cache hint on that part; one with
// no block to mark, or a second on one block, is refused, since the client
// would move it. system limits the blocks to text.
func (d *requestDecoder) parts(where string, role fantasy.Role, content []jsontext.Value, system bool) []fantasy.Part {
	var parts []fantasy.Part
	var marked *fantasy.Part // the part the block before made, if any
	for i := range content {
		at := index(where, i)
		p, kind := d.block(at, role, content[i])
		if d.err != nil {
			return nil
		}
		switch kind {
		case bCache:
			if marked == nil {
				d.fail(at, "a cachePoint must follow the block it marks")
				return nil
			}
			marked.Cache = p.Cache
			marked = nil // a second cachePoint would have no block to mark
		case bPart:
			if system && p.Kind != fantasy.PartText {
				d.fail(at, "system blocks must be text or a cachePoint")
				return nil
			}
			parts = append(parts, p)
			marked = &parts[len(parts)-1]
		default:
			marked = nil // nothing to mark: the block before a cachePoint
		}
	}
	return parts
}

// block maps one content block to a part, a cache hint or nothing.
func (d *requestDecoder) block(where string, role fantasy.Role, v jsontext.Value) (fantasy.Part, blockKind) {
	d.at = where
	if v.Kind() != '{' {
		d.fail(where, "content block must be an object")
		return fantasy.Part{}, bNothing
	}
	var (
		set   uint8
		text  string
		media jsontext.Value // an image or a document
		call  jsontext.Value
		res   jsontext.Value
		reas  jsontext.Value
		cach  jsontext.Value
	)
	d.with(where, v, func(name string) {
		switch name {
		case "text":
			if !d.null() {
				set, text = set|mText, d.str()
			}
		case "image":
			if !d.null() {
				set, media = set|mImage, d.raw()
			}
		case "document":
			if !d.null() {
				set, media = set|mDocument, d.raw()
			}
		case "toolUse":
			if !d.null() {
				set, call = set|mToolUse, d.raw()
			}
		case "toolResult":
			if !d.null() {
				set, res = set|mToolResult, d.raw()
			}
		case "reasoningContent":
			if !d.null() {
				set, reas = set|mReasoning, d.raw()
			}
		case "cachePoint":
			if !d.null() {
				set, cach = set|mCachePoint, d.raw()
			}
		default:
			d.fail(d.at, "content block member "+name+" cannot be represented")
		}
	})
	if d.err != nil {
		return fantasy.Part{}, bNothing
	}
	if set == 0 || set&(set-1) != 0 {
		d.fail(where, "a content block must hold exactly one of text, image, document, toolUse, toolResult, reasoningContent and cachePoint")
		return fantasy.Part{}, bNothing
	}
	switch set {
	case mText:
		if text == "" {
			return fantasy.Part{}, bNothing // the API rejects blank text
		}
		return fantasy.Part{Kind: fantasy.PartText, Text: text}, bPart
	case mImage, mDocument:
		name := "image"
		if set == mDocument {
			name = "document"
		}
		if role == fantasy.RoleAssistant {
			d.fail(where, "an "+name+" block is not valid in an assistant message")
			return fantasy.Part{}, bNothing
		}
		f := d.file(where, media, set == mImage)
		if d.err != nil {
			return fantasy.Part{}, bNothing
		}
		return fantasy.Part{Kind: fantasy.PartFile, File: f}, bPart
	case mToolUse:
		if role != fantasy.RoleAssistant {
			d.fail(where, "a toolUse block is not valid in a user message")
			return fantasy.Part{}, bNothing
		}
		return d.toolUse(where, call)
	case mToolResult:
		if role != fantasy.RoleUser {
			d.fail(where, "a toolResult block is not valid in an assistant message")
			return fantasy.Part{}, bNothing
		}
		return d.toolResult(where, res)
	case mReasoning:
		if role != fantasy.RoleAssistant {
			d.fail(where, "a reasoningContent block is not valid in a user message")
			return fantasy.Part{}, bNothing
		}
		return d.reasoning(where, reas)
	}
	return fantasy.Part{Cache: d.cachePoint(where, cach)}, bCache
}

// toolUse decodes a tool call block.
func (d *requestDecoder) toolUse(where string, v jsontext.Value) (fantasy.Part, blockKind) {
	var id, name string
	var input jsontext.Value
	d.with(where, v, func(member string) {
		switch member {
		case "toolUseId":
			id = d.str()
		case "name":
			name = d.str()
		case "input":
			if !d.null() {
				input = d.raw()
			}
		case "type":
			d.fail(d.at, "a toolUse of type "+d.str()+" cannot be represented")
		default:
			d.fail(d.at, "toolUse member "+member+" cannot be represented")
		}
	})
	switch {
	case d.err != nil:
	case id == "" || name == "":
		d.fail(where, "toolUse block requires a toolUseId and a name")
	case input.Kind() != '{':
		d.fail(where+".input", "toolUse input must be an object")
	case d.rawOK(where+".input", input):
		d.toolBlock(where + ".toolUse")
		return fantasy.Part{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{ID: id, Name: name, Input: input}}, bPart
	}
	return fantasy.Part{}, bNothing
}

// toolResult decodes a tool result block. status "error" is a family member:
// finish decides whether the model's family documents it.
func (d *requestDecoder) toolResult(where string, v jsontext.Value) (fantasy.Part, blockKind) {
	at := where + ".toolResult"
	var id, status string
	var content jsontext.Value
	hasContent := false
	d.with(at, v, func(member string) {
		switch member {
		case "toolUseId":
			id = d.str()
		case "status":
			if !d.null() {
				status = d.str()
			}
		case "content":
			if hasContent = !d.null(); hasContent {
				content = d.raw()
			}
		case "type":
			d.fail(d.at, "a toolResult of type "+d.str()+" cannot be represented")
		default:
			d.fail(d.at, "toolResult member "+member+" cannot be represented")
		}
	})
	if d.err != nil {
		return fantasy.Part{}, bNothing
	}
	switch status {
	case "", ToolResultSuccess:
	case ToolResultError:
		if d.statusAt == "" {
			d.statusAt = at + ".status"
		}
	default:
		d.fail(at+".status", "unsupported toolResult.status "+status)
		return fantasy.Part{}, bNothing
	}
	res := &fantasy.ToolResult{CallID: id, IsError: status == ToolResultError}
	switch {
	case id == "":
		d.fail(at+".toolUseId", "toolResult block requires a toolUseId")
	case !hasContent || content.Kind() != '[':
		d.fail(at+".content", "toolResult requires a content array")
	default:
		res.Parts = d.resultParts(at+".content", content)
	}
	if d.err == nil && len(res.Parts) == 0 {
		d.fail(at+".content", "toolResult requires content that carries something")
	}
	if d.err != nil {
		return fantasy.Part{}, bNothing
	}
	d.toolBlock(at)
	return fantasy.Part{Kind: fantasy.PartToolResult, ToolResult: res}, bPart
}

// resultParts maps the content of a tool result: text and files. An
// element holds one member; a json member cannot be carried.
func (d *requestDecoder) resultParts(where string, content jsontext.Value) []fantasy.Part {
	var parts []fantasy.Part
	d.each(where, content, func(at string, e jsontext.Value) {
		var text string
		var media jsontext.Value
		image := false
		members := 0
		d.with(at, e, func(member string) {
			members++
			switch member {
			case "text":
				if !d.null() {
					text = d.str()
				}
			case "image", "document":
				image = member == "image"
				if !d.null() {
					media = d.raw()
				}
			case "json":
				d.fail(d.at, "a toolResult json member cannot be represented: send the value as text")
			default:
				d.fail(d.at, "toolResult content member "+member+" cannot be represented")
			}
		})
		switch {
		case d.err != nil:
		case members != 1:
			d.fail(at, "a toolResult content block must hold exactly one of text, json, image and document")
		case media != nil:
			if f := d.file(at, media, image); d.err == nil {
				parts = append(parts, fantasy.Part{Kind: fantasy.PartFile, File: f})
			}
		case text != "":
			parts = append(parts, fantasy.Part{Kind: fantasy.PartText, Text: text})
		}
	})
	return parts
}

// each calls f with every element of the array v, in order.
func (d *requestDecoder) each(where string, v jsontext.Value, f func(at string, e jsontext.Value)) {
	dec := jsontext.NewDecoder(bytes.NewReader(v), jsontext.AllowDuplicateNames(true))
	if _, err := dec.ReadToken(); err != nil {
		d.readErr(err)
		return
	}
	for i := 0; dec.PeekKind() != ']' && dec.PeekKind() != 0; i++ {
		e, err := dec.ReadValue()
		if err != nil {
			d.readErr(err)
			return
		}
		f(index(where, i), e)
		if d.err != nil {
			return
		}
	}
}

// toolBlock notes a toolUse or toolResult block at where, which needs
// toolConfig.tools; finish checks it once the tools are known.
func (d *requestDecoder) toolBlock(where string) {
	d.toolBlocks = true
	if d.toolBlockAt == "" {
		d.toolBlockAt = where
	}
}

// reasoning decodes a reasoningContent block: signed text or redacted bytes.
func (d *requestDecoder) reasoning(where string, v jsontext.Value) (fantasy.Part, blockKind) {
	var text jsontext.Value
	var red []byte
	hasRed := false
	d.with(where, v, func(member string) {
		switch member {
		case "reasoningText":
			if !d.null() {
				text = d.raw()
			}
		case "redactedContent":
			if hasRed = !d.null(); hasRed {
				var err error
				red, err = readBytes(d.d, &d.s)
				d.readErr(err)
				if d.err == nil && err != nil {
					d.fail(d.at, "redactedContent is not valid base64")
				}
			}
		default:
			d.fail(d.at, "reasoningContent member "+member+" cannot be represented")
		}
	})
	r := new(fantasy.Reasoning)
	switch {
	case d.err != nil:
	case text != nil && hasRed:
		d.fail(where, "reasoningContent holds reasoningText or redactedContent, not both")
	case hasRed:
		if len(red) == 0 {
			d.fail(where+".redactedContent", "redacted reasoning requires data")
		}
		r.Encrypted = red
	default:
		var sig string
		d.with(where+".reasoningText", text, func(member string) {
			switch member {
			case "text":
				if !d.null() {
					r.Text = d.str()
				}
			case "signature":
				sig = d.str()
			default:
				d.fail(d.at, "reasoningText member "+member+" cannot be represented")
			}
		})
		if text == nil {
			d.fail(where, "reasoningContent requires reasoningText or redactedContent")
		}
		if d.err != nil {
			break
		}
		if sig == "" {
			// Unsigned reasoning would be dropped by the converter, which
			// changes the history: reject it as the model does.
			d.fail(where+".reasoningText.signature", "reasoning text needs its signature to be replayed")
			break
		}
		r.Signature = []byte(sig)
	}
	if d.err != nil {
		return fantasy.Part{}, bNothing
	}
	return fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: r}, bPart
}

// file maps an image or a document block to a File whose media type is
// the block's format, as the client sends it back.
func (d *requestDecoder) file(where string, v jsontext.Value, image bool) *fantasy.File {
	var format, name string
	var source jsontext.Value
	hasSource := false
	d.with(where, v, func(member string) {
		switch member {
		case "format":
			format = d.str()
		case "name":
			if image {
				d.fail(d.at, "image block member name cannot be represented")
			}
			name = d.str()
		case "source":
			if hasSource = !d.null(); hasSource {
				source = d.raw()
			}
		default:
			d.fail(d.at, "block member "+member+" cannot be represented")
		}
	})
	if d.err != nil {
		return nil
	}
	f := &fantasy.File{Name: name}
	if image {
		f.Name = ""
		f.MediaType = "image/" + format
		if format == "" || imageFormat(f.MediaType) != format {
			d.fail(where+".format", "unsupported image format "+format)
			return nil
		}
	} else {
		if f.MediaType = documentMedia(format); f.MediaType == "" {
			d.fail(where+".format", "unsupported document format "+format)
			return nil
		}
		if name == "" || documentName(name, 1) != name {
			d.fail(where+".name", "document names take letters, digits, single spaces, hyphens, parentheses and square brackets; the client would rewrite this one")
			return nil
		}
	}
	if hasSource {
		d.fileSource(where+".source", source, f)
	}
	return f
}

// fileSource decodes the source of a file: bytes inline or an S3 location.
func (d *requestDecoder) fileSource(where string, v jsontext.Value, f *fantasy.File) {
	d.with(where, v, func(member string) {
		switch member {
		case "bytes":
			if d.null() {
				return
			}
			b, err := readBytes(d.d, &d.s)
			if d.readErr(err); d.err == nil && err != nil {
				d.fail(d.at, "bytes is not valid base64")
			}
			f.Data = b
		case "s3Location":
			if !d.null() {
				d.s3Location(d.at, d.raw(), f)
			}
		case "text":
			d.fail(d.at, "a document text source cannot be represented: the client sends the text as bytes")
		default:
			d.fail(d.at, "source member "+member+" cannot be represented")
		}
	})
}

// s3Location decodes an S3 location into the file's URL.
func (d *requestDecoder) s3Location(where string, v jsontext.Value, f *fantasy.File) {
	d.with(where, v, func(member string) {
		switch member {
		case "uri":
			f.URL = d.str()
		case "bucketOwner":
			d.fail(d.at, "s3Location bucketOwner cannot be represented")
		default:
			d.fail(d.at, "s3Location member "+member+" cannot be represented")
		}
	})
	if d.err == nil && !strings.HasPrefix(f.URL, "s3://") {
		d.fail(where+".uri", "Converse reads files from s3:// URIs")
	}
}

// cachePoint decodes a cachePoint block to its hint; type is "default" and
// ttl 5m or 1h.
func (d *requestDecoder) cachePoint(where string, v jsontext.Value) *fantasy.CacheHint {
	var typ, ttl string
	d.with(where, v, func(member string) {
		switch member {
		case "type":
			typ = d.str()
		case "ttl":
			ttl = d.str()
		default:
			d.fail(d.at, "cachePoint member "+member+" cannot be represented")
		}
	})
	switch {
	case d.err != nil:
	case typ != CachePointDefault:
		d.fail(where+".type", "unsupported cachePoint type "+typ)
	case ttl == "":
		return new(fantasy.CacheHint)
	case ttl == "5m":
		return &fantasy.CacheHint{TTL: 5 * time.Minute}
	case ttl == "1h":
		return &fantasy.CacheHint{TTL: time.Hour}
	default:
		d.fail(where+".ttl", "unsupported cachePoint ttl "+ttl)
	}
	return nil
}

// documentMedia is the media type of a document format.
func documentMedia(format string) string {
	switch format {
	case "pdf":
		return "application/pdf"
	case "csv":
		return "text/csv"
	case "txt":
		return "text/plain"
	case "md":
		return "text/markdown"
	case "html":
		return "text/html"
	case "doc":
		return "application/msword"
	case "docx":
		return "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	case "xls":
		return "application/vnd.ms-excel"
	case "xlsx":
		return "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	}
	return ""
}
