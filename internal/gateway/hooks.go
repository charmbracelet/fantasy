package gateway

import (
	"encoding/json/jsontext"
	"strings"
	"time"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/internal/jsonw"
)

// Hooks returns the chatcompletions hooks for one request through
// gateway: reasoning_details decoding and replay, and cache hints on Claude
// prompts.
func Hooks(gateway string, req *fantasy.Request) chatcompletions.Hooks {
	model := req.Model
	claude := IsClaude(model)
	var rp replayer
	return chatcompletions.Hooks{
		Part: func(p *fantasy.Part, m *chatcompletions.Message, extra *map[string]jsontext.Value) bool {
			if p.Kind == fantasy.PartReasoning {
				return rp.add(gateway, model, p.Reasoning, m)
			}
			if claude && p.Cache != nil {
				SetExtra(extra, "cache_control", CacheControl(p.Cache))
			}
			return false
		},
		Member:   NewDecoder(gateway, model).Member,
		Producer: fantasy.ProducerOf(gateway+"/"+FormatUnknown, model),
	}
}

// Prepare does the gateways' shared request-time work: cache hints on the
// tools of Claude requests. w.Tools mirrors src.Tools one to one.
func Prepare(src *fantasy.Request, w *chatcompletions.Request) {
	if !IsClaude(src.Model) || len(w.Tools) != len(src.Tools) {
		return
	}
	for i := range src.Tools {
		if h := src.Tools[i].Cache; h != nil {
			SetExtra(&w.Tools[i].Extra, "cache_control", CacheControl(h))
		}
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

// CacheControl is Anthropic's cache_control for h, as api/messages sends
// it: no ttl member for a hint with no TTL, "5m" up to five minutes, and
// "1h" beyond. A ten-minute hint asks for the hour: it must not fall back
// to the default five minutes.
func CacheControl(h *fantasy.CacheHint) jsontext.Value {
	switch {
	case h == nil, h.TTL == 0:
		return jsontext.Value(`{"type":"ephemeral"}`)
	case h.TTL <= 5*time.Minute:
		return jsontext.Value(`{"type":"ephemeral","ttl":"5m"}`)
	}
	return jsontext.Value(`{"type":"ephemeral","ttl":"1h"}`)
}

// Producer is the fantasy.Reasoning.Producer of reasoning gateway
// ("openrouter", "vercel") returned in format for model; such reasoning
// replays only to the same model through the same gateway. format must be
// one of the exported Format* constants: it is a Producer part, so ":" and
// "#" in it are written as "_", as the decoder reads them, rather than
// splitting the Producer.
func Producer(gateway, format, model string) string {
	if strings.ContainsAny(format, ":#") {
		b := []byte(format)
		for i, c := range b {
			if c == ':' || c == '#' {
				b[i] = '_'
			}
		}
		format = string(b)
	}
	return fantasy.ProducerOf(gateway+"/"+format, model)
}

// SetExtra sets a member in an Extra map, creating it.
func SetExtra(extra *map[string]jsontext.Value, k string, v jsontext.Value) {
	if *extra == nil {
		*extra = make(map[string]jsontext.Value, 1)
	}
	(*extra)[k] = v
}

// replayer builds each assistant message's reasoning_details from its
// reasoning parts, which arrive in order.
type replayer struct{ details []Detail }

// add replays r into m when it came from this gateway and model.
func (rp *replayer) add(gateway, model string, r *fantasy.Reasoning, m *chatcompletions.Message) bool {
	if r == nil {
		return false
	}
	format, ok := FormatOf(gateway, model, r.Producer)
	if !ok {
		return false
	}
	if m.Extra["reasoning_details"] == nil {
		rp.details = rp.details[:0] // a new message
	}
	rp.details = AppendDetails(rp.details, r, format)
	if len(rp.details) > 0 {
		SetExtra(&m.Extra, "reasoning_details", EncodeDetails(rp.details))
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

// AppendDetails appends the elements that replay r in format, each with
// r.ID; EncodeDetails decides which text and summary ids go out. Responses
// text is a summary unless it is signed, which only a text element can
// carry. A signed text block absorbs the unsigned text of its format just
// before it, unless their ids differ, and a Responses summary with its id:
// a stream that closes reasoning for a tool call and gets the signature
// later splits one block into two parts, which must go back as one.
func AppendDetails(details []Detail, r *fantasy.Reasoning, format string) []Detail {
	signed := len(r.Signature) > 0
	if r.Text != "" || signed {
		d := Detail{Type: TypeText, Text: r.Text, ID: r.ID, Format: format}
		if !signed && strings.HasSuffix(format, "-responses-v1") {
			d = Detail{Type: TypeSummary, Summary: r.Text, ID: r.ID, Format: format}
		} else if signed {
			d.Signature = string(r.Signature)
			for n := len(details); n > 0; n-- {
				prev := details[n-1]
				if !absorbs(&d, &prev) {
					break
				}
				d.Text = prev.Text + prev.Summary + d.Text
				if d.ID == "" {
					d.ID = prev.ID
				}
				details = details[:n-1]
			}
		}
		details = append(details, d)
	}
	if len(r.Encrypted) > 0 {
		details = append(details, Detail{Type: TypeEncrypted, Data: string(r.Encrypted), ID: r.ID, Format: format})
	}
	return details
}

// absorbs reports whether signed text d takes in the unsigned prev of its
// format: text with no other id, or a summary of the same id.
func absorbs(d, prev *Detail) bool {
	if prev.Format != d.Format || prev.Signature != "" {
		return false
	}
	switch prev.Type {
	case TypeText:
		return prev.ID == "" || d.ID == "" || prev.ID == d.ID
	case TypeSummary:
		return prev.ID != "" && prev.ID == d.ID
	}
	return false
}

// EncodeDetails encodes a reasoning_details array; every index is 0.
// Encrypted elements keep their ids. A text or summary element sends its id
// only if no encrypted element and no earlier text or summary has it: a
// tool call can split an item's summary and payload into two parts.
func EncodeDetails(details []Detail) jsontext.Value {
	var encrypted, seen map[string]bool
	for _, d := range details {
		if d.Type == TypeEncrypted && d.ID != "" {
			if encrypted == nil {
				encrypted = map[string]bool{}
			}
			encrypted[d.ID] = true
		}
	}
	e := jsonw.Enc{}
	e.List(len(details), func(i int) {
		d := &details[i]
		id := d.ID
		if id != "" && (d.Type == TypeText || d.Type == TypeSummary) {
			if seen[id] || encrypted[id] {
				id = ""
			} else {
				if seen == nil {
					seen = map[string]bool{}
				}
				seen[id] = true
			}
		}
		o := e.Object(nil)
		o.Str("type", d.Type)
		switch d.Type {
		case TypeSummary:
			o.StrAlways("summary", d.Summary)
		case TypeText:
			o.StrAlways("text", d.Text)
			o.Str("signature", d.Signature)
		default:
			o.Str("data", d.Data)
		}
		o.Str("id", id)
		o.Str("format", d.Format)
		o.Int("index", 0)
		o.End()
	})
	return e.B
}
