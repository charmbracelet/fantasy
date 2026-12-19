package messages

import (
	"bytes"
	"encoding/json/jsontext"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonr"
)

// citations returns the citation objects of a text block's citations
// member, each a copy of its bytes, in order. The array stays raw through
// the wire types (ContentBlock.Extra), so what a stream reads and what a
// whole reply reads are the same bytes the API sent.
func citations(v jsontext.Value) []jsontext.Value {
	if v.Kind() != '[' {
		return nil
	}
	d := jsontext.NewDecoder(bytes.NewReader(v), jsontext.AllowDuplicateNames(true))
	if t, err := d.ReadToken(); err != nil || t.Kind() != '[' {
		return nil
	}
	var out []jsontext.Value
	for d.PeekKind() != ']' {
		c, err := jsonr.Raw(d)
		if err != nil {
			return out
		}
		out = append(out, c)
	}
	return out
}

// annotations converts citation objects to fantasy Annotations for
// producer. Only the members shared by citation types are typed (see
// fantasy.Annotation); the rest, such as a document's index, a search
// result's encrypted_index, or any type this version does not know, stay
// in Raw.
func annotations(cs []jsontext.Value, producer string) []fantasy.Annotation {
	if len(cs) == 0 {
		return nil
	}
	out := make([]fantasy.Annotation, len(cs))
	for i, c := range cs {
		out[i] = annotation(c, producer)
	}
	return out
}

// annotation types one citation object. A value that is not an object
// (a null entry, a host's shorthand) is kept as Raw alone: dropping it
// would change the count the provider sent.
func annotation(c jsontext.Value, producer string) fantasy.Annotation {
	a := fantasy.Annotation{Producer: producer, Start: -1, End: -1, Raw: c}
	if c.Kind() != '{' {
		return a
	}
	var s []byte
	d := jsontext.NewDecoder(bytes.NewReader(c), jsontext.AllowDuplicateNames(true))
	_ = jsonr.Object(d, &s, API, func(name []byte) (err error) {
		switch string(name) {
		case "type":
			a.Type, err = jsonr.String(d, &s, API)
		case "url":
			a.URL, err = jsonr.String(d, &s, API)
		case "title", "document_title":
			a.Title, err = jsonr.String(d, &s, API)
		case "cited_text":
			a.CitedText, err = jsonr.String(d, &s, API)
		case "start_char_index", "start_char", "start_page_number", "start_block_index":
			a.Start, err = index(d)
		case "end_char_index", "end_char", "end_page_number", "end_block_index":
			a.End, err = index(d)
		default:
			err = d.SkipValue()
		}
		// c is a complete JSON value, so an error is a member of a type
		// this version does not expect (already consumed): the field keeps
		// its zero value, Raw has what was sent, and the rest are typed.
		return nil
	})
	return a
}

// index reads a location as start and end: a null or non-integer leaves
// the -1 the annotation started with. null is told apart first, since
// jsonr.Int reads null as 0, which is a valid index.
func index(d *jsontext.Decoder) (int, error) {
	if d.PeekKind() == 'n' {
		return -1, d.SkipValue()
	}
	n, err := jsonr.Int(d, API)
	if err != nil {
		return -1, nil
	}
	return int(n), nil
}
