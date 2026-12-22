package generatecontent

import (
	"charm.land/fantasy/v2/internal/enccache"
	"charm.land/fantasy/v2/internal/encstate"
)

// cache writes r's contents, or its tools, from an encodeCache. It is
// a func value made only by EncodeState, so programs that never make a
// fantasy.EncodeCache link none of the caching code; a func type, not
// an interface, because asserting to it costs encode a pointer compare
// and the binary one small type, where an interface needs an itab.
type cache = func(e *enc, r *Request, tools bool)

// encodeCache is this package's fantasy.EncodeCache state: the contents
// and tools of the last request, with their encodings (see enccache).
// Merged roles and the current turn's skip signatures are settled while
// converting, so a content they touch is simply a changed content.
type encodeCache struct {
	contents enccache.List[Content]
	tools    enccache.List[Tool]
}

// EncodeState is fantasy.NewEncodeCache's hook for encoders, of no use
// elsewhere: its result is internal.
func (c *Client) EncodeState() encstate.State { return new(encodeCache).write }

func (c *encodeCache) write(e *enc, r *Request, tools bool) {
	if tools {
		c.tools.Write(&e.Enc, r.Tools, equalTool, cloneTool, e.tool)
	} else {
		c.contents.Write(&e.Enc, r.Contents, equalContent, cloneContent, e.content)
	}
}

// equal* compare every field, nil-ness included (see enccache);
// TestCacheCodecs checks they miss none.

func equalContent(a, b *Content) bool {
	return a.Role == b.Role && enccache.Slice(a.Parts, b.Parts, equalPart)
}

func cloneContent(c *Content) Content {
	return Content{Role: c.Role, Parts: enccache.CloneSlice(c.Parts, clonePart)}
}

func equalPart(a, b *Part) bool {
	return a.Text == b.Text && a.Thought == b.Thought && enccache.Bytes(a.ThoughtSignature, b.ThoughtSignature) &&
		equalBlob(a.InlineData, b.InlineData) && enccache.Ptr(a.FileData, b.FileData) &&
		equalCall(a.FunctionCall, b.FunctionCall) && equalResponse(a.FunctionResponse, b.FunctionResponse) &&
		enccache.Extra(a.Extra, b.Extra) && enccache.Bytes(a.Raw, b.Raw)
}

func clonePart(p *Part) Part {
	c := *p
	c.ThoughtSignature = enccache.CloneBytes(p.ThoughtSignature)
	if b := p.InlineData; b != nil {
		c.InlineData = &Blob{MimeType: b.MimeType, Data: enccache.CloneBytes(b.Data)}
	}
	c.FileData = enccache.ClonePtr(p.FileData)
	if f := p.FunctionCall; f != nil {
		fc := *f
		fc.Args = enccache.CloneBytes(f.Args)
		fc.Extra = enccache.CloneExtra(f.Extra)
		c.FunctionCall = &fc
	}
	if f := p.FunctionResponse; f != nil {
		fr := *f
		fr.Response = enccache.CloneBytes(f.Response)
		fr.Extra = enccache.CloneExtra(f.Extra)
		c.FunctionResponse = &fr
	}
	c.Extra = enccache.CloneExtra(p.Extra)
	c.Raw = enccache.CloneBytes(p.Raw)
	return c
}

func equalBlob(a, b *Blob) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.MimeType == b.MimeType && enccache.Bytes(a.Data, b.Data)
}

func equalCall(a, b *FunctionCall) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.ID == b.ID && a.Name == b.Name && enccache.Bytes(a.Args, b.Args) && enccache.Extra(a.Extra, b.Extra)
}

func equalResponse(a, b *FunctionResponse) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.ID == b.ID && a.Name == b.Name && enccache.Bytes(a.Response, b.Response) &&
		enccache.Extra(a.Extra, b.Extra) && a.text == b.text && a.isErr == b.isErr
}

func equalTool(a, b *Tool) bool {
	return enccache.Slice(a.FunctionDeclarations, b.FunctionDeclarations, equalDeclaration) &&
		enccache.Extra(a.Extra, b.Extra)
}

func cloneTool(t *Tool) Tool {
	return Tool{FunctionDeclarations: enccache.CloneSlice(t.FunctionDeclarations, cloneDeclaration), Extra: enccache.CloneExtra(t.Extra)}
}

func equalDeclaration(a, b *FunctionDeclaration) bool {
	return a.Name == b.Name && a.Description == b.Description &&
		enccache.Bytes(a.ParametersJSONSchema, b.ParametersJSONSchema) &&
		enccache.Bytes(a.Parameters, b.Parameters) && enccache.Extra(a.Extra, b.Extra)
}

func cloneDeclaration(f *FunctionDeclaration) FunctionDeclaration {
	c := *f
	c.ParametersJSONSchema = enccache.CloneBytes(f.ParametersJSONSchema)
	c.Parameters = enccache.CloneBytes(f.Parameters)
	c.Extra = enccache.CloneExtra(f.Extra)
	return c
}
