package fantasy

import (
	"bytes"
	"encoding/json/jsontext"
	"fmt"
	"strconv"
	"time"
)

// CacheHint is persisted inside Message, Part, ToolSpec and agent.State,
// so its TTL needs a stable JSON form. encoding/json/v2 refuses to
// marshal a time.Duration without a format option, and encoding/json
// writes it as integer nanoseconds; both are replaced by the duration
// string, {"ttl":"1h0m0s"}. Decoding also takes integer nanoseconds, the
// form encoding/json used to write.

// MarshalJSONTo implements the encoding/json/v2 MarshalerTo interface.
func (h CacheHint) MarshalJSONTo(enc *jsontext.Encoder) error {
	if err := enc.WriteToken(jsontext.BeginObject); err != nil {
		return err
	}
	if h.TTL != 0 {
		if err := enc.WriteToken(jsontext.String("ttl")); err != nil {
			return err
		}
		if err := enc.WriteToken(jsontext.String(h.TTL.String())); err != nil {
			return err
		}
	}
	return enc.WriteToken(jsontext.EndObject)
}

// MarshalJSON implements the encoding/json Marshaler interface.
func (h CacheHint) MarshalJSON() ([]byte, error) {
	if h.TTL == 0 {
		return []byte("{}"), nil
	}
	b := append([]byte(`{"ttl":"`), h.TTL.String()...)
	return append(b, `"}`...), nil
}

// UnmarshalJSONFrom implements the encoding/json/v2 UnmarshalerFrom
// interface. Unknown members are skipped.
func (h *CacheHint) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	*h = CacheHint{}
	if dec.PeekKind() == 'n' {
		_, err := dec.ReadToken()
		return err
	}
	tok, err := dec.ReadToken()
	if err != nil {
		return err
	}
	if tok.Kind() != '{' {
		return fmt.Errorf("fantasy: cache hint is a JSON %v, not an object", tok.Kind())
	}
	for dec.PeekKind() != '}' {
		name, err := dec.ReadToken()
		if err != nil {
			return err
		}
		if name.String() != "ttl" {
			if err := dec.SkipValue(); err != nil {
				return err
			}
			continue
		}
		v, err := dec.ReadToken()
		if err != nil {
			return err
		}
		switch v.Kind() {
		case '"':
			if h.TTL, err = time.ParseDuration(v.String()); err != nil {
				return fmt.Errorf("fantasy: cache hint ttl: %w", err)
			}
		case '0':
			if h.TTL, err = parseNanos(v.String()); err != nil {
				return fmt.Errorf("fantasy: cache hint ttl: %w", err)
			}
		case 'n':
		default:
			return fmt.Errorf("fantasy: cache hint ttl is a JSON %v", v.Kind())
		}
	}
	_, err = dec.ReadToken()
	return err
}

// UnmarshalJSON implements the encoding/json Unmarshaler interface.
func (h *CacheHint) UnmarshalJSON(b []byte) error {
	return h.UnmarshalJSONFrom(jsontext.NewDecoder(bytes.NewReader(b)))
}

func parseNanos(s string) (time.Duration, error) {
	n, err := strconv.ParseInt(s, 10, 64)
	return time.Duration(n), err
}
