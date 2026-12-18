package gateway

import (
	"encoding/json/jsontext"
	"strings"
	"time"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/internal/jsonw"
)

// Hooks returns the chatcompletions hooks for one request through gateway:
// reasoning_details decoding and replay, cache hints for Claude models, and
// apply, which sets the gateway's typed options on the wire request.
func Hooks(gateway string, req *fantasy.Request, apply func(w *chatcompletions.Request) error) chatcompletions.Hooks {
	model := req.Model
	claude := IsClaude(model)
	return chatcompletions.Hooks{
		Part: func(p *fantasy.Part, m *chatcompletions.Message, extra *map[string]jsontext.Value) bool {
			if p.Kind == fantasy.PartReasoning {
				return replay(gateway, model, p.Reasoning, m)
			}
			if claude && p.Cache != nil {
				SetExtra(extra, "cache_control", CacheControl(p.Cache))
			}
			return false
		},
		Request:  apply,
		Member:   NewDecoder(gateway, model).Member,
		Producer: fantasy.ProducerOf(gateway+"/"+FormatUnknown, model),
	}
}

// IsClaude reports whether model is an Anthropic model, which takes
// cache_control breakpoints on content.
func IsClaude(model string) bool {
	if strings.HasPrefix(model, "anthropic/") {
		return true
	}
	// ASCII folding: strings.ToLower would link the Unicode case tables.
	for i := 0; i+6 <= len(model); i++ {
		if model[i]|0x20 == 'c' && model[i+1]|0x20 == 'l' && model[i+2]|0x20 == 'a' && model[i+3]|0x20 == 'u' && model[i+4]|0x20 == 'd' && model[i+5]|0x20 == 'e' {
			return true
		}
	}
	return false
}

// CacheControl is Anthropic's cache_control for h.
func CacheControl(h *fantasy.CacheHint) jsontext.Value {
	if h.TTL >= time.Hour {
		return jsontext.Value(`{"type":"ephemeral","ttl":"1h"}`)
	}
	return jsontext.Value(`{"type":"ephemeral"}`)
}

// SetExtra sets a member in an Extra map, creating it.
func SetExtra(extra *map[string]jsontext.Value, k string, v jsontext.Value) {
	if *extra == nil {
		*extra = make(map[string]jsontext.Value, 1)
	}
	(*extra)[k] = v
}

// replay adds r to m's reasoning_details when it came from this gateway
// and model.
func replay(gateway, model string, r *fantasy.Reasoning, m *chatcompletions.Message) bool {
	if r == nil {
		return false
	}
	format, ok := FormatOf(gateway, model, r.Producer)
	if !ok {
		return false
	}
	if list := AppendReplay(m.Extra["reasoning_details"], r, format); list != nil {
		SetExtra(&m.Extra, "reasoning_details", list)
	}
	return true
}

// FormatOf returns the reasoning_details format of a Producer made by
// gateway for model.
func FormatOf(gateway, model, producer string) (string, bool) {
	p, _, _ := strings.Cut(producer, "#")
	api, m, ok := strings.Cut(p, ":")
	if !ok || m != model {
		return "", false
	}
	format, ok := strings.CutPrefix(api, gateway+"/")
	return format, ok && format != ""
}

// AppendReplay appends r's elements, in format, to the reasoning_details
// array list (nil for a new one). It returns list unchanged when r has
// nothing to send.
func AppendReplay(list jsontext.Value, r *fantasy.Reasoning, format string) jsontext.Value {
	text := r.Text != "" || len(r.Signature) > 0 && len(r.Encrypted) == 0
	if !text && len(r.Encrypted) == 0 {
		return list
	}
	e := jsonw.Enc{}
	if len(list) > 1 {
		e.B = append(e.B, list[:len(list)-1]...)
	} else {
		e.B = append(e.B, '[')
	}
	elem := func() jsonw.Obj {
		if len(e.B) > 1 {
			e.B = append(e.B, ',')
		}
		return e.Object(nil)
	}
	if text {
		o := elem()
		if strings.HasSuffix(format, "-responses-v1") {
			o.Str("type", TypeSummary)
			o.StrAlways("summary", r.Text)
		} else {
			o.Str("type", TypeText)
			o.StrAlways("text", r.Text)
			if len(r.Encrypted) == 0 {
				o.Str("signature", string(r.Signature))
			}
		}
		o.Str("format", format)
		o.Int("index", 0)
		o.End()
	}
	if len(r.Encrypted) > 0 {
		o := elem()
		o.Str("type", TypeEncrypted)
		o.Str("data", string(r.Encrypted))
		o.Str("id", string(r.Signature))
		o.Str("format", format)
		o.Int("index", 0)
		o.End()
	}
	return append(e.B, ']')
}
