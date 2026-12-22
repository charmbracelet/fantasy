package responses

import (
	"bytes"
	"encoding/json/jsontext"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/jsonr"
)

// annotations returns the annotation objects of an output_text part's
// annotations member, nil when it has none. Each is a copy of its bytes
// as the API sent the object.
func annotations(v jsontext.Value) []jsontext.Value { return jsonr.RawArray(v) }

// partAnnotations returns the annotations of a final item's content parts,
// in order; carried is false when no part carries the member, as a
// cut-off item's do not. An empty array is carried: the final item is
// the source of truth even then. A null member is the absence of one: a
// server that streamed annotation.added events and then serialises an
// empty slice as null must not erase them.
func partAnnotations(ps []ContentPart) (out []jsontext.Value, carried bool) {
	for i := range ps {
		if ps[i].Annotations.Kind() == 'n' {
			continue
		}
		if ps[i].Annotations != nil {
			carried = true
			out = append(out, annotations(ps[i].Annotations)...)
		}
	}
	return out, carried
}

// toAnnotations converts annotation objects to fantasy.Annotations for
// producer. The location and the URL or title are typed; a file's id,
// name and index, and any type this version does not know, stay in Raw.
func toAnnotations(as []jsontext.Value, producer string) []fantasy.Annotation {
	if len(as) == 0 {
		return nil
	}
	out := make([]fantasy.Annotation, len(as))
	for i, a := range as {
		out[i] = annotation(a, producer)
	}
	return out
}

// annotation types one annotation object. A value that is not an object
// is kept as Raw alone, so the count is what the provider sent.
func annotation(a jsontext.Value, producer string) fantasy.Annotation {
	an := fantasy.Annotation{Producer: producer, Start: -1, End: -1, Raw: a}
	if a.Kind() != '{' {
		return an
	}
	var s []byte
	d := jsontext.NewDecoder(bytes.NewReader(a), jsontext.AllowDuplicateNames(true))
	_ = jsonr.Object(d, &s, API, func(name []byte) error {
		switch string(name) {
		case "type":
			an.Type, _ = jsonr.String(d, &s, API)
		case "url":
			an.URL, _ = jsonr.String(d, &s, API)
		case "title":
			an.Title, _ = jsonr.String(d, &s, API)
		case "start_index":
			an.Start, _ = index(d)
		case "end_index":
			an.End, _ = index(d)
		default:
			_ = d.SkipValue()
		}
		// a is a complete JSON value, so an error is a member of a type
		// this version does not expect (already consumed): the field keeps
		// its zero value, Raw has what was sent, and the rest are typed.
		return nil
	})
	return an
}

// index reads a location as start or end. jsonr.Int reads null as 0,
// which is a valid index, so null is told apart first; a non-integer
// leaves the -1 the annotation started with.
func index(d *jsontext.Decoder) (int, error) {
	if d.PeekKind() == 'n' {
		return -1, d.SkipValue()
	}
	n, err := jsonr.Int(d, API)
	if err != nil {
		return -1, nil //nolint:nilerr // left unset; Raw has what was sent
	}
	return int(n), nil
}
