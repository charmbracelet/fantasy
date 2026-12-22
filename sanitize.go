package fantasy

import "strings"

// Sanitize returns msgs made safe to send to model of api, with the same
// matching as Reasoning.From: an empty model accepts any model of api, and
// a "#tag" on Producer is ignored.
//
// For a gateway's model, pass the gateway's name as api ("openrouter",
// "vercel": Describe(m).Provider, not its API): unlike From, Sanitize then
// also keeps what that gateway produced, "gateway/format:model". The wire
// API ("chatcompletions") does not match it, as it cannot tell one
// gateway's signatures from another's.
//
// Reasoning from another producer loses Signature, Encrypted and ID, which
// only its producer accepts; its Text stays, since some APIs take foreign
// reasoning text back (DeepSeek-style replay) and each encoder decides
// whether to send it. Reasoning left with no text is dropped, as are
// provider parts from another producer, and so is a message left with no
// parts. Annotations are kept whatever their Producer: no API takes them
// back, so none can reject them, and their URLs and CitedText are model
// output, as safe to keep as the Text they annotate.
//
// The api encoders remain the authority on what replays and drop what
// their API would reject; Sanitize is for when the history must be trimmed
// before it reaches one (persisting, a gateway, a model switch). Match
// their rules: messages and generatecontent accept signed reasoning across
// models of the same API, and converse across one base model, so pass
// model "" for them and let the encoder decide; responses and
// chatcompletions bind it to the exact model.
//
// msgs is never modified. The result shares memory with it, and is msgs
// itself when nothing needed to change: treat the result as read-only too,
// since editing it in place can edit msgs. Clone the owning Request, or
// copy the parts, before editing.
func Sanitize(msgs []Message, api, model string) []Message {
	var out []Message
	for i, m := range msgs {
		parts, changed := sanitizeParts(m.Parts, api, model)
		if !changed {
			if out != nil {
				out = append(out, m)
			}
			continue
		}
		if out == nil {
			out = append(make([]Message, 0, len(msgs)), msgs[:i]...)
		}
		if len(parts) > 0 {
			m.Parts = parts
			out = append(out, m)
		}
	}
	if out == nil {
		return msgs
	}
	return out
}

// sanitizeParts copies parts on the first one that changes.
func sanitizeParts(parts []Part, api, model string) ([]Part, bool) {
	var out []Part
	for i, p := range parts {
		q, keep, changed := sanitizePart(p, api, model)
		if !changed {
			if out != nil {
				out = append(out, p)
			}
			continue
		}
		if out == nil {
			out = append(make([]Part, 0, len(parts)), parts[:i]...)
		}
		if keep {
			out = append(out, q)
		}
	}
	return out, out != nil
}

func sanitizePart(p Part, api, model string) (q Part, keep, changed bool) {
	switch {
	case p.Kind == PartReasoning && p.Reasoning != nil && !replayable(p.Reasoning.Producer, api, model):
		r := *p.Reasoning
		if r.Signature == nil && r.Encrypted == nil && r.ID == "" {
			return p, true, false // only text, already portable
		}
		if r.Text == "" {
			return p, false, true
		}
		r.Signature, r.Encrypted, r.ID = nil, nil, ""
		p.Reasoning = &r
		return p, true, true
	case p.Kind == PartProvider && p.Provider != nil && !replayable(p.Provider.Producer, api, model):
		return p, false, true
	}
	return p, true, false
}

// replayable is producedBy, also matching a gateway's name against its
// "gateway/format:model" producers.
func replayable(producer, api, model string) bool {
	if producedBy(producer, api, model) {
		return true
	}
	gateway, rest, ok := strings.Cut(producer, "/")
	format, _, _ := strings.Cut(rest, ":")
	return ok && gateway == api && format != "" && producedBy(rest, format, model)
}
