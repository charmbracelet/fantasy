package generatecontent

import (
	"bytes"
	"encoding/base64"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"

	"charm.land/fantasy/v2/internal/jsonr"
)

// The decoders walk tokens by hand, so the package never imports
// encoding/json/v2 (whose init alone costs ~270 KiB of binary). The same
// code serves the stream (one reused Response per chunk) and whole
// replies; streams skip the members no event needs.

// names are the strings jsonr.Name returns without allocating.
var names = [...]string{
	RoleModel, RoleUser, FinishStop, FinishMaxTokens, FinishSafety, FinishRecitation,
	FinishMalformedFunctionCall, FinishOther, FinishBlocklist, FinishProhibitedContent,
	FinishSPII, FinishLanguage, FinishMissingThoughtSignature, FinishUnexpectedToolCall,
	FinishTooManyToolCalls, FinishImageSafety,
}

var (
	errTrailing = errors.New("generatecontent: trailing data after the JSON value")
	errBool     = errors.New("generatecontent: expected boolean")
)

// UnmarshalJSONFrom decodes a whole reply or chunk.
func (r *Response) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	*r = Response{}
	var s []byte
	return r.decode(d, &s, true, false)
}

// decode reads a response into r, reusing r's slices; strings equal to
// the previous chunk's are kept rather than reallocated. full also keeps
// the members the stream ignores. capture is Options.CaptureExtra: it
// copies unmodeled top-level members into infoExtra for ResponseInfo.Extra.
//
//go:noinline
func (r *Response) decode(d *jsontext.Decoder, s *[]byte, full, capture bool) error {
	cands := r.Candidates[:0]
	r.PromptFeedback = PromptFeedback{}
	r.UsageMetadata = UsageMetadata{}
	r.Error, r.Extra = nil, nil
	r.usageRaw = r.usageRaw[:0]
	err := jsonr.Object(d, s, API, func(name []byte) (err error) {
		switch string(name) {
		case "candidates":
			cands, err = decodeCandidates(d, s, cands, full)
		case "usageMetadata":
			if full {
				err = r.UsageMetadata.decode(d)
				break
			}
			var v jsontext.Value
			if v, err = d.ReadValue(); err == nil && v.Kind() != 'n' {
				r.usageRaw = append(r.usageRaw, v...)
			}
		case "modelVersion":
			if !capture {
				err = keep(d, s, &r.ModelVersion)
				break
			}
			var v jsontext.Value
			if v, err = d.ReadValue(); err != nil {
				return err
			}
			err = keepValue(v, s, &r.ModelVersion)
			jsonr.KeepInfoExtraKey(&r.infoExtra, "modelVersion", v)
		case "responseId":
			err = keep(d, s, &r.ResponseID)
		case "promptFeedback":
			if !capture {
				err = r.PromptFeedback.decode(d, s, full)
				break
			}
			var v jsontext.Value
			if v, err = d.ReadValue(); err != nil {
				return err
			}
			jsonr.KeepInfoExtraKey(&r.infoExtra, "promptFeedback", v)
			if v.Kind() == 'n' {
				return nil
			}
			sub := jsontext.NewDecoder(bytes.NewReader(v), jsontext.AllowDuplicateNames(true))
			err = r.PromptFeedback.decode(sub, s, full)
		case "error":
			if d.PeekKind() == 'n' {
				return d.SkipValue()
			}
			r.Error = new(Status)
			err = r.Error.decode(d, s)
		default:
			if !capture {
				if !full {
					return d.SkipValue()
				}
				return jsonr.Extra(d, &r.Extra, name)
			}
			key := string(name)
			var v jsontext.Value
			if v, err = d.ReadValue(); err != nil {
				return err
			}
			if full {
				jsonr.ExtraValueKey(&r.Extra, key, v)
			}
			jsonr.KeepInfoExtraKey(&r.infoExtra, key, v)
		}
		return err
	})
	r.Candidates = cands
	return err
}

// keep reads a string into *dst, allocating only when it changed.
func keep(d *jsontext.Decoder, s *[]byte, dst *string) error {
	v, err := d.ReadValue()
	if err != nil {
		return err
	}
	return keepValue(v, s, dst)
}

// keepValue is keep for a value already read.
func keepValue(v jsontext.Value, s *[]byte, dst *string) error {
	b, err := jsonr.StrValue(v, s, API)
	if err == nil && string(b) != *dst {
		*dst = string(b)
	}
	return err
}

// grow returns xs one longer, reusing storage when there is capacity.
func grow[T any](xs []T) ([]T, *T) {
	if len(xs) < cap(xs) {
		xs = xs[:len(xs)+1]
	} else {
		var zero T
		xs = append(xs, zero)
	}
	return xs, &xs[len(xs)-1]
}

func decodeCandidates(d *jsontext.Decoder, s *[]byte, cands []Candidate, full bool) ([]Candidate, error) {
	err := array(d, func() error {
		var c *Candidate
		cands, c = grow(cands)
		parts := c.Content.Parts[:0]
		*c = Candidate{}
		c.Content.Parts = parts
		if d.PeekKind() == 'n' {
			return d.SkipValue()
		}
		return c.decode(d, s, full)
	})
	return cands, err
}

// array walks the elements of the next array (null is empty).
func array(d *jsontext.Decoder, f func() error) error {
	t, err := d.ReadToken()
	if err != nil {
		return err
	}
	switch t.Kind() {
	case '[':
	case 'n':
		return nil
	default:
		return fmt.Errorf("%s: expected array, got %s", API, t.Kind())
	}
	for d.PeekKind() != ']' {
		if err := f(); err != nil {
			return err
		}
	}
	_, err = d.ReadToken()
	return err
}

//go:noinline
func (c *Candidate) decode(d *jsontext.Decoder, s *[]byte, full bool) error {
	return jsonr.Object(d, s, API, func(name []byte) (err error) {
		switch string(name) {
		case "content":
			err = c.Content.decode(d, s)
		case "finishReason":
			c.FinishReason, err = jsonr.Name(d, s, API, names[:])
		case "index":
			var i int64
			i, err = jsonr.Int(d, API)
			c.Index = int(i)
		case "finishMessage":
			// Kept on the stream path too: it is the only explanation of
			// MALFORMED_FUNCTION_CALL and the other failure finishes.
			c.FinishMessage, err = jsonr.String(d, s, API)
		default:
			if !full {
				return d.SkipValue()
			}
			err = jsonr.Extra(d, &c.Extra, name)
		}
		return err
	})
}

// decode reads a content, reusing c.Parts.
//
//go:noinline
func (c *Content) decode(d *jsontext.Decoder, s *[]byte) error {
	parts := c.Parts[:0]
	c.Role = ""
	err := jsonr.Object(d, s, API, func(name []byte) (err error) {
		switch string(name) {
		case "role":
			c.Role, err = jsonr.Name(d, s, API, names[:])
		case "parts":
			err = array(d, func() error {
				var p *Part
				parts, p = grow(parts)
				*p = Part{}
				return p.decode(d, s)
			})
		default:
			err = d.SkipValue()
		}
		return err
	})
	c.Parts = parts
	return err
}

//go:noinline
func (p *Part) decode(d *jsontext.Decoder, s *[]byte) error {
	return jsonr.Object(d, s, API, func(name []byte) (err error) {
		switch string(name) {
		case "text":
			p.Text, err = jsonr.String(d, s, API)
		case "thought":
			p.Thought, err = readBool(d)
		case "thoughtSignature":
			p.ThoughtSignature, err = readBytes(d, s)
		default:
			err = p.coldMember(d, s, name)
		}
		return err
	})
}

// coldMember reads the members text deltas never carry.
func (p *Part) coldMember(d *jsontext.Decoder, s *[]byte, name []byte) (err error) {
	switch string(name) {
	case "functionCall", "functionResponse", "inlineData", "fileData":
		if d.PeekKind() == 'n' {
			return d.SkipValue() // a nil pointer, as reflection leaves it
		}
	}
	switch string(name) {
	case "functionCall":
		p.FunctionCall = new(FunctionCall)
		err = p.FunctionCall.decode(d, s)
	case "functionResponse":
		p.FunctionResponse = new(FunctionResponse)
		err = p.FunctionResponse.decode(d, s)
	case "inlineData":
		b := new(Blob)
		p.InlineData = b
		err = jsonr.Object(d, s, API, func(name []byte) (err error) {
			switch string(name) {
			case "mimeType":
				b.MimeType, err = jsonr.String(d, s, API)
			case "data":
				b.Data, err = readBytes(d, s)
			default:
				err = d.SkipValue()
			}
			return err
		})
	case "fileData":
		f := new(FileData)
		p.FileData = f
		err = jsonr.Object(d, s, API, func(name []byte) (err error) {
			switch string(name) {
			case "mimeType":
				f.MimeType, err = jsonr.String(d, s, API)
			case "fileUri":
				f.FileURI, err = jsonr.String(d, s, API)
			default:
				err = d.SkipValue()
			}
			return err
		})
	default:
		err = jsonr.Extra(d, &p.Extra, name)
	}
	return err
}

func (f *FunctionCall) decode(d *jsontext.Decoder, s *[]byte) error {
	return jsonr.Object(d, s, API, func(name []byte) (err error) {
		switch string(name) {
		case "id":
			f.ID, err = jsonr.String(d, s, API)
		case "name":
			f.Name, err = jsonr.String(d, s, API)
		case "args":
			f.Args, err = jsonr.Raw(d)
		default:
			err = jsonr.Extra(d, &f.Extra, name)
		}
		return err
	})
}

func (f *FunctionResponse) decode(d *jsontext.Decoder, s *[]byte) error {
	return jsonr.Object(d, s, API, func(name []byte) (err error) {
		switch string(name) {
		case "id":
			f.ID, err = jsonr.String(d, s, API)
		case "name":
			f.Name, err = jsonr.String(d, s, API)
		case "response":
			f.Response, err = jsonr.Raw(d)
		default:
			err = jsonr.Extra(d, &f.Extra, name)
		}
		return err
	})
}

// parseUsage decodes raw usageMetadata, kept by the stream decoder.
func parseUsage(raw []byte) (UsageMetadata, error) {
	var u UsageMetadata
	if len(raw) == 0 {
		return u, nil
	}
	err := u.decode(jsontext.NewDecoder(bytes.NewReader(raw)))
	return u, err
}

//go:noinline
func (u *UsageMetadata) decode(d *jsontext.Decoder) error {
	var s []byte
	return jsonr.Object(d, &s, API, func(name []byte) (err error) {
		var dst *int64
		switch string(name) {
		case "promptTokenCount":
			dst = &u.PromptTokenCount
		case "cachedContentTokenCount":
			dst = &u.CachedContentTokenCount
		case "candidatesTokenCount":
			dst = &u.CandidatesTokenCount
		case "toolUsePromptTokenCount":
			dst = &u.ToolUsePromptTokenCount
		case "thoughtsTokenCount":
			dst = &u.ThoughtsTokenCount
		case "totalTokenCount":
			dst = &u.TotalTokenCount
		default:
			return d.SkipValue() // per-modality details, serviceTier
		}
		*dst, err = jsonr.Int(d, API)
		return err
	})
}

func (f *PromptFeedback) decode(d *jsontext.Decoder, s *[]byte, full bool) error {
	return jsonr.Object(d, s, API, func(name []byte) (err error) {
		switch string(name) {
		case "blockReason":
			f.BlockReason, err = jsonr.String(d, s, API)
		case "blockReasonMessage":
			f.BlockReasonMessage, err = jsonr.String(d, s, API)
		default:
			if !full {
				return d.SkipValue()
			}
			err = jsonr.Extra(d, &f.Extra, name)
		}
		return err
	})
}

func (st *Status) decode(d *jsontext.Decoder, s *[]byte) error {
	return jsonr.Object(d, s, API, func(name []byte) (err error) {
		switch string(name) {
		case "code":
			var c int64
			c, err = jsonr.Int(d, API)
			st.Code = int(c)
		case "message":
			st.Message, err = jsonr.String(d, s, API)
		case "status":
			st.Status, err = jsonr.String(d, s, API)
		case "details":
			err = array(d, func() error {
				v, err := jsonr.Raw(d)
				st.Details = append(st.Details, v)
				return err
			})
		default:
			err = d.SkipValue()
		}
		return err
	})
}

func readBool(d *jsontext.Decoder) (bool, error) {
	t, err := d.ReadToken()
	if err != nil {
		return false, err
	}
	switch t.Kind() {
	case 't', 'f':
		return t.Bool(), nil
	case 'n':
		return false, nil
	}
	return false, errBool
}

// readBytes reads a standard base64 string (or null) as bytes, as
// reflective decoding into []byte does.
func readBytes(d *jsontext.Decoder, s *[]byte) ([]byte, error) {
	v, err := d.ReadValue()
	if err != nil {
		return nil, err
	}
	switch v.Kind() {
	case 'n':
		return nil, nil
	case '"':
	default:
		return nil, fmt.Errorf("%s: expected base64 string, got %s", API, v.Kind())
	}
	b := v[1 : len(v)-1]
	if bytes.IndexByte(b, '\\') >= 0 {
		if *s, err = jsontext.AppendUnquote((*s)[:0], v); err != nil {
			return nil, err
		}
		b = *s
	}
	out, err := base64.StdEncoding.AppendDecode(make([]byte, 0, base64.StdEncoding.DecodedLen(len(b))), b)
	if err != nil {
		// Protobuf JSON also takes URL-safe base64, which SkipSignature is.
		out, err = base64.URLEncoding.AppendDecode(out[:0], b)
	}
	if err != nil || len(b) != base64.StdEncoding.EncodedLen(len(out)) { // \r and \n are not base64, as for json.Unmarshal
		return nil, fmt.Errorf("%s: invalid base64", API)
	}
	return out, nil
}

// UnmarshalJSONFrom decodes a part, accepting URL-safe base64 for
// SkipSignature as the API does.
func (p *Part) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	*p = Part{}
	var s []byte
	if d.PeekKind() == 'n' {
		return d.SkipValue()
	}
	return p.decode(d, &s)
}

// chunkDecoder decodes stream payloads with no per-chunk setup cost: the
// jsontext decoder reads straight from the SSE reader's buffer.
type chunkDecoder struct {
	bb      bytes.Buffer
	dec     jsontext.Decoder
	scratch []byte
	capture bool // Options.CaptureExtra
}

func (x *chunkDecoder) decode(data []byte, r *Response) error {
	// bb aliases data; every value decoded from it is copied before
	// decode returns, so nothing outlives the SSE reader's buffer.
	x.bb = *bytes.NewBuffer(data)
	x.dec.Reset(&x.bb, jsontext.AllowDuplicateNames(true))
	if err := r.decode(&x.dec, &x.scratch, false, x.capture); err != nil {
		return err
	}
	// PeekKind returns 0 both at EOF and before a byte that cannot start a
	// token (x, }, ~, NUL), so it alone would let trailing garbage
	// through. Only io.EOF from the next token means the value was it all.
	if _, err := x.dec.ReadToken(); err != io.EOF {
		return errTrailing
	}
	return nil
}

// parseError reads an error body; foreign bodies leave it empty.
func parseError(b []byte) Status {
	var st Status
	var s []byte
	d := jsontext.NewDecoder(bytes.NewReader(b))
	if d.PeekKind() == '[' {
		// Some Google surfaces wrap the error in an array: [{"error":{...}}].
		_, _ = d.ReadToken()
	}
	_ = jsonr.Object(d, &s, API, func(name []byte) error {
		if string(name) == "error" {
			return st.decode(d, &s)
		}
		return d.SkipValue()
	})
	return st
}
