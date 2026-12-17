package chatcompletions

import (
	"encoding/json/jsontext"
	"errors"
)

// The decoders below serve server-side and user code calling json.Unmarshal
// on the wire types. They walk tokens by hand, like the chunk decoder, so
// this package never imports encoding/json/v2.

var errContent = errors.New("chatcompletions: content must be a string or an array")

// UnmarshalJSONFrom accepts a string, null, or an array of parts.
func (c *Content) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	*c = Content{}
	d := ChunkDecoder{KeepExtra: true, dec: dec}
	switch dec.PeekKind() {
	case 'n':
		return dec.SkipValue()
	case '"':
		var err error
		c.Text, err = d.str("")
		return err
	case '[':
	default:
		return errContent
	}
	c.Parts = []ContentPart{}
	if _, err := dec.ReadToken(); err != nil {
		return err
	}
	for dec.PeekKind() != ']' {
		var p ContentPart
		if err := d.contentPart(&p); err != nil {
			return err
		}
		c.Parts = append(c.Parts, p)
	}
	_, err := dec.ReadToken()
	return err
}

func (d *ChunkDecoder) contentPart(p *ContentPart) error {
	return d.members(func(k []byte) (err error) {
		switch string(k) {
		case "type":
			p.Type, err = d.str("")
		case "text":
			p.Text, err = d.str("")
		case "refusal":
			p.Refusal, err = d.str("")
		case "image_url":
			p.ImageURL = new(ImageURL)
			err = d.members(func(k []byte) (err error) {
				switch string(k) {
				case "url":
					p.ImageURL.URL, err = d.str("")
				case "detail":
					p.ImageURL.Detail, err = d.str("")
				default:
					err = d.dec.SkipValue()
				}
				return err
			})
		case "input_audio":
			p.InputAudio = new(InputAudio)
			err = d.members(func(k []byte) (err error) {
				switch string(k) {
				case "data":
					p.InputAudio.Data, err = d.str("")
				case "format":
					p.InputAudio.Format, err = d.str("")
				default:
					err = d.dec.SkipValue()
				}
				return err
			})
		case "file":
			p.File = new(FileData)
			err = d.members(func(k []byte) (err error) {
				switch string(k) {
				case "file_data":
					p.File.FileData, err = d.str("")
				case "file_id":
					p.File.FileID, err = d.str("")
				case "filename":
					p.File.Filename, err = d.str("")
				default:
					err = d.dec.SkipValue()
				}
				return err
			})
		default:
			err = d.extra(&p.Extra, k)
		}
		return err
	})
}

// members calls f for each member name of an object; f reads the value.
// null is accepted as an empty object.
func (d *ChunkDecoder) members(f func(name []byte) error) error {
	ok, err := d.open('{')
	if !ok || err != nil {
		return err
	}
	for d.dec.PeekKind() != '}' {
		k, err := d.name()
		if err != nil {
			return err
		}
		if err := f(k); err != nil {
			return err
		}
	}
	_, err = d.dec.ReadToken()
	return err
}

// UnmarshalJSONFrom accepts "auto", "none", "required" or a named function.
func (t *ToolChoice) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	*t = ToolChoice{}
	d := ChunkDecoder{dec: dec}
	if dec.PeekKind() == '"' {
		var err error
		t.Mode, err = d.str("")
		return err
	}
	var typ string
	err := d.members(func(k []byte) (err error) {
		switch string(k) {
		case "type":
			typ, err = d.str("")
		case "function":
			err = d.members(func(k []byte) (err error) {
				if string(k) == "name" {
					t.Function, err = d.str("")
					return err
				}
				return d.dec.SkipValue()
			})
		default:
			err = dec.SkipValue()
		}
		return err
	})
	if t.Function == "" {
		t.Mode = typ
	}
	return err
}

// UnmarshalJSONFrom accepts a string or an array of strings.
func (s *Stop) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	*s = nil
	d := ChunkDecoder{dec: dec}
	switch dec.PeekKind() {
	case '"':
		v, err := d.str("")
		*s = Stop{v}
		return err
	case '[':
		dec.ReadToken()
		for dec.PeekKind() != ']' {
			v, err := d.str("")
			if err != nil {
				return err
			}
			*s = append(*s, v)
		}
		_, err := dec.ReadToken()
		return err
	}
	return dec.SkipValue()
}

// UnmarshalJSONFrom accepts an object, where code and param may be strings
// or numbers, or a bare message string.
func (e *ErrorBody) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	d := ChunkDecoder{dec: dec}
	v, _, err := d.errorBody()
	*e = v
	return err
}
