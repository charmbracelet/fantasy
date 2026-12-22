package converse

import (
	"charm.land/fantasy/v2/internal/enccache"
	"charm.land/fantasy/v2/internal/encstate"
)

// cache writes r's messages, or its tools, from an encodeCache. It is
// a func value made only by EncodeState, so programs that never make a
// fantasy.EncodeCache link none of the caching code; a func type, not
// an interface, because asserting to it costs encode a pointer compare
// and the binary one small type, where an interface needs an itab.
type cache = func(e *enc, r *Request, tools bool)

// encodeCache is this package's fantasy.EncodeCache state: the messages
// and tools of the last request, with their encodings (see enccache).
// Consecutive messages of one role are merged while converting, so a
// message that gains blocks is simply a changed message.
type encodeCache struct {
	msgs  enccache.List[Message]
	tools enccache.List[Tool]
}

// EncodeState is fantasy.NewEncodeCache's hook for encoders, of no use
// elsewhere: its result is internal.
func (c *Client) EncodeState() encstate.State { return new(encodeCache).write }

func (c *encodeCache) write(e *enc, r *Request, tools bool) {
	if tools {
		c.tools.Write(&e.Enc, r.ToolConfig.Tools, equalTool, cloneTool, e.tool)
	} else {
		c.msgs.Write(&e.Enc, r.Messages, equalMessage, cloneMessage, e.message)
	}
}

// equal* compare every field, nil-ness included (see enccache);
// TestCacheCodecs checks they miss none.

func equalMessage(a, b *Message) bool {
	return a.Role == b.Role && enccache.Slice(a.Content, b.Content, equalBlock)
}

func cloneMessage(m *Message) Message {
	return Message{Role: m.Role, Content: enccache.CloneSlice(m.Content, cloneBlock)}
}

func equalBlock(a, b *ContentBlock) bool {
	return a.Text == b.Text && equalImage(a.Image, b.Image) && equalDocument(a.Document, b.Document) &&
		equalToolUse(a.ToolUse, b.ToolUse) && equalToolResult(a.ToolResult, b.ToolResult) &&
		equalReasoning(a.ReasoningContent, b.ReasoningContent) && enccache.Ptr(a.CachePoint, b.CachePoint) &&
		enccache.Extra(a.Extra, b.Extra)
}

func cloneBlock(b *ContentBlock) ContentBlock {
	c := *b
	c.Image = cloneImage(b.Image)
	c.Document = cloneDocument(b.Document)
	if t := b.ToolUse; t != nil {
		u := *t
		u.Input = enccache.CloneBytes(t.Input)
		c.ToolUse = &u
	}
	if t := b.ToolResult; t != nil {
		r := *t
		r.Content = enccache.CloneSlice(t.Content, cloneResultContent)
		c.ToolResult = &r
	}
	if r := b.ReasoningContent; r != nil {
		c.ReasoningContent = &ReasoningContentBlock{
			ReasoningText:   enccache.ClonePtr(r.ReasoningText),
			RedactedContent: enccache.CloneBytes(r.RedactedContent),
		}
	}
	c.CachePoint = enccache.ClonePtr(b.CachePoint)
	c.Extra = enccache.CloneExtra(b.Extra)
	return c
}

func equalImage(a, b *ImageBlock) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Format == b.Format && enccache.Bytes(a.Source.Bytes, b.Source.Bytes) &&
		enccache.Ptr(a.Source.S3Location, b.Source.S3Location)
}

func cloneImage(m *ImageBlock) *ImageBlock {
	if m == nil {
		return nil
	}
	c := *m
	c.Source.Bytes = enccache.CloneBytes(m.Source.Bytes)
	c.Source.S3Location = enccache.ClonePtr(m.Source.S3Location)
	return &c
}

func equalDocument(a, b *DocumentBlock) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Format == b.Format && a.Name == b.Name && enccache.Bytes(a.Source.Bytes, b.Source.Bytes) &&
		a.Source.Text == b.Source.Text && enccache.Ptr(a.Source.S3Location, b.Source.S3Location)
}

func cloneDocument(d *DocumentBlock) *DocumentBlock {
	if d == nil {
		return nil
	}
	c := *d
	c.Source.Bytes = enccache.CloneBytes(d.Source.Bytes)
	c.Source.S3Location = enccache.ClonePtr(d.Source.S3Location)
	return &c
}

func equalToolUse(a, b *ToolUseBlock) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.ToolUseID == b.ToolUseID && a.Name == b.Name && enccache.Bytes(a.Input, b.Input) && a.Type == b.Type
}

func equalToolResult(a, b *ToolResultBlock) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.ToolUseID == b.ToolUseID && enccache.Slice(a.Content, b.Content, equalResultContent) &&
		a.Status == b.Status && a.Type == b.Type
}

func equalResultContent(a, b *ToolResultContent) bool {
	return a.Text == b.Text && enccache.Bytes(a.JSON, b.JSON) && equalImage(a.Image, b.Image) &&
		equalDocument(a.Document, b.Document) && enccache.Extra(a.Extra, b.Extra)
}

func cloneResultContent(r *ToolResultContent) ToolResultContent {
	c := *r
	c.JSON = enccache.CloneBytes(r.JSON)
	c.Image = cloneImage(r.Image)
	c.Document = cloneDocument(r.Document)
	c.Extra = enccache.CloneExtra(r.Extra)
	return c
}

func equalReasoning(a, b *ReasoningContentBlock) bool {
	if a == nil || b == nil {
		return a == b
	}
	return enccache.Ptr(a.ReasoningText, b.ReasoningText) && enccache.Bytes(a.RedactedContent, b.RedactedContent)
}

func equalTool(a, b *Tool) bool {
	if !enccache.Ptr(a.CachePoint, b.CachePoint) || !enccache.Extra(a.Extra, b.Extra) {
		return false
	}
	sa, sb := a.ToolSpec, b.ToolSpec
	if sa == nil || sb == nil {
		return sa == sb
	}
	return sa.Name == sb.Name && sa.Description == sb.Description &&
		enccache.Bytes(sa.InputSchema.JSON, sb.InputSchema.JSON) && enccache.Extra(sa.Extra, sb.Extra)
}

func cloneTool(t *Tool) Tool {
	c := *t
	if s := t.ToolSpec; s != nil {
		cs := *s
		cs.InputSchema.JSON = enccache.CloneBytes(s.InputSchema.JSON)
		cs.Extra = enccache.CloneExtra(s.Extra)
		c.ToolSpec = &cs
	}
	c.CachePoint = enccache.ClonePtr(t.CachePoint)
	c.Extra = enccache.CloneExtra(t.Extra)
	return c
}
