package fantasy

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"fmt"
	"slices"
	"strconv"
	"time"
)

// CacheConversation returns middleware that keeps a growing conversation
// cached: on every request it marks a cache breakpoint on the last system
// part and on the newest message part, so each call reads what the last
// one wrote. A ttl of 0 means the API default.
//
// Only parts an API can mark count, so empty text, reasoning and provider
// parts are passed over for the one before them, and a part that already
// has a hint keeps it. It adds at most two breakpoints; the Messages API
// allows four per request. The caller's request and history are not
// touched. APIs without explicit breakpoints ignore the marks.
//
// A hint already there keeps its own TTL, so a request can end up mixing
// TTLs. The Messages API requires longer TTLs to come before shorter ones
// (in the order tools, system, messages) and rejects a request otherwise: a
// 1h ttl here after a 5m hint of the caller's is such a request.
func CacheConversation(ttl time.Duration) Middleware {
	return Rewrite(func(_ context.Context, r *Request) (*Request, error) {
		r.System, _ = cacheLast(r.System, ttl)
		for i, m := range slices.Backward(r.Messages) {
			if parts, ok := cacheLast(m.Parts, ttl); ok {
				r.Messages = slices.Clone(r.Messages)
				r.Messages[i].Parts = parts
				break
			}
		}
		return r, nil
	})
}

// cacheLast returns parts with a breakpoint on the last one that can hold
// it, in a copy, and whether there is one.
func cacheLast(parts []Part, ttl time.Duration) ([]Part, bool) {
	for i, p := range slices.Backward(parts) {
		switch p.Kind {
		case PartText:
			if p.Text == "" {
				continue // encoders drop it, and the mark with it
			}
		case PartFile, PartToolCall, PartToolResult:
		default:
			continue
		}
		if p.Cache == nil {
			parts = slices.Clone(parts)
			parts[i] = p.Cached(ttl)
		}
		return parts, true
	}
	return parts, false
}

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
