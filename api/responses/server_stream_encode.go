package responses

import (
	"bytes"
	"encoding/json/jsontext"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonr"
	"charm.land/fantasy/v2/internal/jsonw"
)

// The JSON of the output items and their parts, which StreamEncoder's events
// and EncodeResponse's reply share.

// locate writes the item and output index members of a per-item event.
func (e *enc) locate(o *jsonw.Obj, it *serverItem) {
	if it.id != "" && it.kind != fantasy.PartProvider {
		o.StrAlways("item_id", it.id)
	}
	o.Int("output_index", int64(it.index))
}

// contentPart writes an output_text content part.
func (e *enc) contentPart(it *serverItem) {
	p := e.Object(nil)
	p.StrAlways("type", PartOutputText)
	p.StrAlways("text", it.text)
	if p.Name("annotations") {
		e.List(len(it.annots), func(i int) { e.Raw(it.annots[i].Raw) })
	}
	p.End()
}

// summaryPart writes a summary_text part.
func (e *enc) summaryPart(text string) {
	p := e.Object(nil)
	p.StrAlways("type", PartSummaryText)
	p.StrAlways("text", text)
	p.End()
}

var itemTypes = [...]string{
	fantasy.PartText:      ItemMessage,
	fantasy.PartReasoning: ItemReasoning,
	fantasy.PartToolCall:  ItemFunctionCall,
}

// itemAdded writes the output_item.added item of a part.
func (e *enc) itemAdded(it *serverItem) {
	if it.kind == fantasy.PartProvider {
		o := e.Object(nil)
		o.StrAlways("type", it.typ)
		o.Str("id", rawID(it.raw))
		o.StrAlways("status", "in_progress")
		o.End()
		return
	}
	o := e.Object(nil)
	o.StrAlways("type", itemTypes[it.kind])
	e.itemID(&o, it)
	o.StrAlways("status", "in_progress")
	switch it.kind {
	case fantasy.PartText:
		o.StrAlways("role", "assistant")
		if o.Name("content") {
			e.B = append(e.B, '[', ']')
		}
	case fantasy.PartReasoning:
		if o.Name("summary") {
			e.B = append(e.B, '[', ']')
		}
		o.Str("encrypted_content", it.enc)
	case fantasy.PartToolCall:
		o.StrAlways("call_id", it.callID)
		o.StrAlways("name", it.name)
		o.StrAlways("arguments", "")
	}
	o.End()
}

// outputItem writes a finished output item, or a provider part's item as
// it came. Its status is completed, or incomplete for a tool call the model
// was cut off in.
func (e *enc) outputItem(it *serverItem) {
	if it.kind == fantasy.PartProvider {
		e.Raw(it.raw)
		return
	}
	status := "completed"
	if it.invalid {
		status = "incomplete"
	}
	o := e.Object(nil)
	o.StrAlways("type", itemTypes[it.kind])
	e.itemID(&o, it)
	o.StrAlways("status", status)
	switch it.kind {
	case fantasy.PartText:
		o.StrAlways("role", "assistant")
		if o.Name("content") {
			e.List(1, func(int) { e.contentPart(it) })
		}
	case fantasy.PartReasoning:
		if o.Name("summary") {
			e.List(boolInt(it.text != ""), func(int) { e.summaryPart(it.text) })
		}
		o.Str("encrypted_content", it.enc)
	case fantasy.PartToolCall:
		o.StrAlways("call_id", it.callID)
		o.StrAlways("name", it.name)
		o.StrAlways("arguments", it.text)
	}
	o.End()
}

// itemID writes an item's id, the one the part carried or the one generated
// when it opened. Every output item gets one, as the API's do.
func (e *enc) itemID(o *jsonw.Obj, it *serverItem) {
	if it.id != "" {
		o.StrAlways("id", it.id)
	}
}

// rawID is the id member of a provider item, "" when it has none.
func rawID(raw jsontext.Value) string {
	var s []byte
	id := ""
	d := jsontext.NewDecoder(bytes.NewReader(raw), jsontext.AllowDuplicateNames(true))
	_ = jsonr.Object(d, &s, API, func(name []byte) error {
		if string(name) == "id" {
			id, _ = jsonr.String(d, &s, API)
			return nil
		}
		return d.SkipValue()
	})
	return id
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
