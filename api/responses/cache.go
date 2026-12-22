package responses

import (
	"charm.land/fantasy/v2/internal/enccache"
	"charm.land/fantasy/v2/internal/encstate"
)

// cache writes r's input items, or its tools, from an encodeCache. It is
// a func value made only by EncodeState, so programs that never make a
// fantasy.EncodeCache link none of the caching code; a func type, not
// an interface, because asserting to it costs encode a pointer compare
// and the binary one small type, where an interface needs an itab.
type cache = func(e *enc, r *Request, tools bool)

// encodeCache is this package's fantasy.EncodeCache state: the input
// items and tools of the last request, with their encodings (see
// enccache).
type encodeCache struct {
	items enccache.List[Item]
	tools enccache.List[Tool]
}

// EncodeState is fantasy.NewEncodeCache's hook for encoders, of no use
// elsewhere: its result is internal.
func (c *Client) EncodeState() encstate.State { return new(encodeCache).write }

func (c *encodeCache) write(e *enc, r *Request, tools bool) {
	if tools {
		c.tools.Write(&e.Enc, r.Tools, equalTool, cloneTool, e.tool)
	} else {
		c.items.Write(&e.Enc, r.Input, equalItem, cloneItem, e.item)
	}
}

// equal* compare every field, nil-ness included (see enccache);
// TestCacheCodecs checks they miss none.

func equalItem(a, b *Item) bool {
	return a.Type == b.Type && a.ID == b.ID && a.Role == b.Role && equalContent(&a.Content, &b.Content) &&
		a.Status == b.Status && a.CallID == b.CallID && a.Name == b.Name && a.Arguments == b.Arguments &&
		equalContent(&a.Output, &b.Output) && enccache.Slice(a.Summary, b.Summary, equalPart) &&
		a.EncryptedContent == b.EncryptedContent && enccache.Extra(a.Extra, b.Extra) &&
		enccache.Bytes(a.Raw, b.Raw)
}

func cloneItem(it *Item) Item {
	c := *it
	c.Content.Parts = enccache.CloneSlice(it.Content.Parts, clonePart)
	c.Output.Parts = enccache.CloneSlice(it.Output.Parts, clonePart)
	c.Summary = enccache.CloneSlice(it.Summary, clonePart)
	c.Extra = enccache.CloneExtra(it.Extra)
	c.Raw = enccache.CloneBytes(it.Raw)
	return c
}

func equalContent(a, b *Content) bool {
	return a.Text == b.Text && enccache.Slice(a.Parts, b.Parts, equalPart)
}

func equalPart(a, b *ContentPart) bool {
	return a.Type == b.Type && a.Text == b.Text && a.Refusal == b.Refusal && a.ImageURL == b.ImageURL &&
		a.Detail == b.Detail && a.FileID == b.FileID && a.FileData == b.FileData &&
		a.FileURL == b.FileURL && a.Filename == b.Filename && enccache.Bytes(a.Annotations, b.Annotations) &&
		enccache.Extra(a.Extra, b.Extra)
}

func clonePart(p *ContentPart) ContentPart {
	c := *p
	c.Annotations = enccache.CloneBytes(p.Annotations)
	c.Extra = enccache.CloneExtra(p.Extra)
	return c
}

func equalTool(a, b *Tool) bool {
	return a.Type == b.Type && a.Name == b.Name && a.Description == b.Description &&
		enccache.Bytes(a.Parameters, b.Parameters) && enccache.Ptr(a.Strict, b.Strict) &&
		enccache.Extra(a.Extra, b.Extra)
}

func cloneTool(t *Tool) Tool {
	c := *t
	c.Parameters = enccache.CloneBytes(t.Parameters)
	c.Strict = enccache.ClonePtr(t.Strict)
	c.Extra = enccache.CloneExtra(t.Extra)
	return c
}
