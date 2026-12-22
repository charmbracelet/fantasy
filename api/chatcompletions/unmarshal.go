package chatcompletions

import (
	"encoding/json/jsontext"
	"errors"
)

// The decoders below serve server-side and user code calling json.Unmarshal
// on the wire types. They read the raw value and walk it with the chunk
// scanner, so this package never imports encoding/json/v2.

var errContent = errors.New("chatcompletions: content must be a string or an array")

// scan reads the next value from dec and runs f over it.
func scan(dec *jsontext.Decoder, f func(d *ChunkDecoder) error) error {
	raw, err := dec.ReadValue()
	if err != nil {
		return err
	}
	d := ChunkDecoder{KeepExtra: true}
	d.s.reset(raw)
	if err := f(&d); err != nil {
		return err
	}
	return d.s.end()
}

// UnmarshalJSONFrom accepts a string, null, or an array of parts.
func (c *Content) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	*c = Content{}
	return scan(dec, func(d *ChunkDecoder) error {
		s := &d.s
		switch s.peek() {
		case 'n':
			s.skip()
		case '"':
			c.Text = s.str("")
		case '[':
			c.Parts = []ContentPart{}
			for ok := s.firstElem(); ok; ok = s.nextElem() {
				var p ContentPart
				d.contentPart(&p)
				c.Parts = append(c.Parts, p)
			}
		default:
			return errContent
		}
		return s.err
	})
}

func (d *ChunkDecoder) contentPart(p *ContentPart) {
	s := &d.s
	for k := s.first(); k != nil; k = s.next() {
		switch string(k) {
		case "type":
			p.Type = s.str("")
		case "text":
			p.Text = s.str("")
		case "refusal":
			p.Refusal = s.str("")
		case "image_url":
			p.ImageURL = new(ImageURL)
			for k := s.first(); k != nil; k = s.next() {
				switch string(k) {
				case "url":
					p.ImageURL.URL = s.str("")
				case "detail":
					p.ImageURL.Detail = s.str("")
				default:
					s.skip()
				}
			}
		case "input_audio":
			p.InputAudio = new(InputAudio)
			for k := s.first(); k != nil; k = s.next() {
				switch string(k) {
				case "data":
					p.InputAudio.Data = s.str("")
				case "format":
					p.InputAudio.Format = s.str("")
				default:
					s.skip()
				}
			}
		case "file":
			p.File = new(FileData)
			for k := s.first(); k != nil; k = s.next() {
				switch string(k) {
				case "file_data":
					p.File.FileData = s.str("")
				case "file_id":
					p.File.FileID = s.str("")
				case "filename":
					p.File.Filename = s.str("")
				default:
					s.skip()
				}
			}
		default:
			d.extra(p, &p.Extra, k, nil)
		}
	}
}

// UnmarshalJSONFrom accepts "auto", "none", "required" or a named function.
func (t *ToolChoice) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	*t = ToolChoice{}
	return scan(dec, func(d *ChunkDecoder) error {
		s := &d.s
		if s.peek() == '"' {
			t.Mode = s.str("")
			return s.err
		}
		var typ string
		for k := s.first(); k != nil; k = s.next() {
			switch string(k) {
			case "type":
				typ = s.str("")
			case "function":
				for k := s.first(); k != nil; k = s.next() {
					if string(k) == "name" {
						t.Function = s.str("")
					} else {
						s.skip()
					}
				}
			default:
				s.skip()
			}
		}
		if t.Function == "" {
			t.Mode = typ
		}
		return s.err
	})
}

// UnmarshalJSONFrom accepts a string or an array of strings.
func (st *Stop) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	*st = nil
	return scan(dec, func(d *ChunkDecoder) error {
		s := &d.s
		if s.peek() == '"' {
			*st = Stop{s.str("")}
			return s.err
		}
		for ok := s.firstElem(); ok; ok = s.nextElem() {
			*st = append(*st, s.str(""))
		}
		return s.err
	})
}

// UnmarshalJSONFrom accepts an object, where code and param may be strings
// or numbers, or a bare message string.
func (e *ErrorBody) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	return scan(dec, func(d *ChunkDecoder) error {
		*e, _ = d.s.errorBody()
		return d.s.err
	})
}
