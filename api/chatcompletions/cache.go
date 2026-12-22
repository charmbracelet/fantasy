package chatcompletions

import (
	"charm.land/fantasy/v2/internal/enccache"
	"charm.land/fantasy/v2/internal/encstate"
)

// cache writes r's messages, or its tools, from an encodeCache. It is a
// func value made only by EncodeState, so programs that never make a
// fantasy.EncodeCache link none of the caching code; a func type, not
// an interface, because asserting to it costs encode a pointer compare
// and the binary one small type, where an interface needs an itab.
type cache = func(e *enc, r *Request, tools bool)

// encodeCache is this package's fantasy.EncodeCache state: the messages
// and tools of the last request, with their encodings (see enccache).
type encodeCache struct {
	msgs  enccache.List[Message]
	tools enccache.List[Tool]
}

// EncodeState is fantasy.NewEncodeCache's hook for encoders, of no use
// elsewhere: its result is internal.
func (c *Client) EncodeState() encstate.State { return new(encodeCache).write }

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
	return a.Role == b.Role && equalContent(&a.Content, &b.Content) && a.Name == b.Name &&
		a.ReasoningContent == b.ReasoningContent && a.Refusal == b.Refusal &&
		enccache.Slice(a.ToolCalls, b.ToolCalls, equalToolCall) && a.ToolCallID == b.ToolCallID &&
		enccache.Extra(a.Extra, b.Extra)
}

func cloneMessage(m *Message) Message {
	c := *m
	c.Content.Parts = enccache.CloneSlice(m.Content.Parts, cloneContentPart)
	c.ToolCalls = enccache.CloneSlice(m.ToolCalls, cloneToolCall)
	c.Extra = enccache.CloneExtra(m.Extra)
	return c
}

func equalContent(a, b *Content) bool {
	return a.Text == b.Text && enccache.Slice(a.Parts, b.Parts, equalContentPart)
}

func equalContentPart(a, b *ContentPart) bool {
	return a.Type == b.Type && a.Text == b.Text && a.Refusal == b.Refusal &&
		enccache.Ptr(a.ImageURL, b.ImageURL) && enccache.Ptr(a.InputAudio, b.InputAudio) &&
		enccache.Ptr(a.File, b.File) && enccache.Extra(a.Extra, b.Extra)
}

func cloneContentPart(p *ContentPart) ContentPart {
	c := *p
	c.ImageURL = enccache.ClonePtr(p.ImageURL)
	c.InputAudio = enccache.ClonePtr(p.InputAudio)
	c.File = enccache.ClonePtr(p.File)
	c.Extra = enccache.CloneExtra(p.Extra)
	return c
}

func equalToolCall(a, b *ToolCall) bool {
	return enccache.Ptr(a.Index, b.Index) && a.ID == b.ID && a.Type == b.Type &&
		a.Function == b.Function && enccache.Extra(a.Extra, b.Extra)
}

func cloneToolCall(t *ToolCall) ToolCall {
	c := *t
	c.Index = enccache.ClonePtr(t.Index)
	c.Extra = enccache.CloneExtra(t.Extra)
	return c
}

func equalTool(a, b *Tool) bool {
	fa, fb := &a.Function, &b.Function
	return a.Type == b.Type && fa.Name == fb.Name && fa.Description == fb.Description &&
		enccache.Bytes(fa.Parameters, fb.Parameters) && enccache.Ptr(fa.Strict, fb.Strict) &&
		enccache.Extra(a.Extra, b.Extra)
}

func cloneTool(t *Tool) Tool {
	c := *t
	c.Function.Parameters = enccache.CloneBytes(t.Function.Parameters)
	c.Function.Strict = enccache.ClonePtr(t.Function.Strict)
	c.Extra = enccache.CloneExtra(t.Extra)
	return c
}
