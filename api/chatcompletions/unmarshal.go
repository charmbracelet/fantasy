package chatcompletions

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
)

// The decoders below serve server-side and user code calling json.Unmarshal
// on the wire types. The client never reaches them, so the reflective json
// engine is not linked into programs that only stream.

// UnmarshalJSONFrom accepts a string, null, or an array of parts.
func (c *Content) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	*c = Content{}
	switch dec.PeekKind() {
	case 'n':
		_, err := dec.ReadToken()
		return err
	case '"':
		t, err := dec.ReadToken()
		c.Text = t.String()
		return err
	case '[':
		c.Parts = []ContentPart{}
		return json.UnmarshalDecode(dec, &c.Parts)
	}
	return errors.New("chatcompletions: content must be a string or an array")
}

// UnmarshalJSONFrom accepts "auto", "none", "required" or a named function.
func (t *ToolChoice) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	*t = ToolChoice{}
	if dec.PeekKind() == '"' {
		tok, err := dec.ReadToken()
		t.Mode = tok.String()
		return err
	}
	var v struct {
		Type     string `json:"type"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if err := json.UnmarshalDecode(dec, &v); err != nil {
		return err
	}
	t.Function = v.Function.Name
	if t.Function == "" {
		t.Mode = v.Type
	}
	return nil
}

// UnmarshalJSONFrom accepts a string or an array of strings.
func (s *Stop) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	switch dec.PeekKind() {
	case 'n':
		*s = nil
		_, err := dec.ReadToken()
		return err
	case '"':
		tok, err := dec.ReadToken()
		*s = Stop{tok.String()}
		return err
	}
	return json.UnmarshalDecode(dec, (*[]string)(s))
}

// UnmarshalJSONFrom accepts an object, where code and param may be strings
// or numbers, or a bare message string.
func (e *ErrorBody) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	d := ChunkDecoder{dec: dec}
	v, _, err := d.errorBody()
	*e = v
	return err
}
