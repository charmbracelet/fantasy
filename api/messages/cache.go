package messages

import (
	"charm.land/fantasy/v2/internal/enccache"
)

// cache writes r's messages, or its tools, from an encodeCache. It is
// a func value made only by EncodeState, so programs that never bind a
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

// EncodeState implements fantasy.EncodeCache's hook for encoders.
func (c *Client) EncodeState(prev any) any {
	if s, ok := prev.(cache); ok {
		return s
	}
	return new(encodeCache).write
}

func (c *encodeCache) write(e *enc, r *Request, tools bool) {
	if tools {
		c.tools.Write(&e.Enc, r.Tools, equalTool, cloneTool, e.tool)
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
	return a.Type == b.Type && a.Text == b.Text && equalSource(a.Source, b.Source) &&
		a.Title == b.Title && a.Context == b.Context && a.Thinking == b.Thinking &&
		a.Signature == b.Signature && a.Data == b.Data && a.ID == b.ID && a.Name == b.Name &&
		enccache.Bytes(a.Input, b.Input) && a.ToolUseID == b.ToolUseID &&
		enccache.Slice(a.Content, b.Content, equalBlock) && a.IsError == b.IsError &&
		enccache.Ptr(a.CacheControl, b.CacheControl) && enccache.Extra(a.Extra, b.Extra) &&
		enccache.Bytes(a.Raw, b.Raw)
}

func cloneBlock(b *ContentBlock) ContentBlock {
	c := *b
	if b.Source != nil {
		s := *b.Source
		s.Extra = enccache.CloneExtra(s.Extra)
		c.Source = &s
	}
	c.Input = enccache.CloneBytes(b.Input)
	c.Content = enccache.CloneSlice(b.Content, cloneBlock)
	c.CacheControl = enccache.ClonePtr(b.CacheControl)
	c.Extra = enccache.CloneExtra(b.Extra)
	c.Raw = enccache.CloneBytes(b.Raw)
	return c
}

func equalSource(a, b *Source) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Type == b.Type && a.MediaType == b.MediaType && a.Data == b.Data && a.URL == b.URL &&
		enccache.Extra(a.Extra, b.Extra)
}

func equalTool(a, b *Tool) bool {
	return a.Type == b.Type && a.Name == b.Name && a.Description == b.Description &&
		enccache.Bytes(a.InputSchema, b.InputSchema) && enccache.Ptr(a.CacheControl, b.CacheControl) &&
		enccache.Extra(a.Extra, b.Extra)
}

func cloneTool(t *Tool) Tool {
	c := *t
	c.InputSchema = enccache.CloneBytes(t.InputSchema)
	c.CacheControl = enccache.ClonePtr(t.CacheControl)
	c.Extra = enccache.CloneExtra(t.Extra)
	return c
}
