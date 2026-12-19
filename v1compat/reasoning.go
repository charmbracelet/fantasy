package v1compat

import (
	"encoding/base64"
	"encoding/json"
	"strings"

	v1 "charm.land/fantasy"
	v2 "charm.land/fantasy/v2"
)

// Reasoning crosses in two layers. The carrier layer is exact: each
// reasoning or provider part leaving v2 is stored whole (Producer too)
// under the "v1compat" key of the v1 metadata, and a v1 part that still has
// it returns to v2 unchanged, so gateway reasoning_details and provider
// blocks survive. The typed layer is for callers that keep only v1's own
// metadata (Crush does): the 1:1 cases map to the types v1's providers
// use, so type assertions keep working, and map back as reasoning
// produced for the current model:
//
//	anthropic.reasoning_metadata        Signature, RedactedData <-> Signature, Encrypted (messages)
//	google.reasoning_metadata           Signature (base64), ToolID <-> Signature, ID     (generatecontent)
//	openai.responses.reasoning_metadata ItemID, EncryptedContent <-> ID, Encrypted       (responses)
//
// Lossy: OpenAI's Summary list is one text; reasoning of other APIs (chat
// completions, gateways, converse) has no v1 type and, without the
// carrier, returns as chat-completions reasoning text. Typed values are
// built through v1's registry, so they exist only if the program links
// the provider package.
const (
	carrierKey  = "v1compat"
	carrierType = "v1compat.part"
)

var reasoningTypes = map[string]struct{ key, typ string }{ // v2 API -> v1 key and type id
	"messages":        {"anthropic", "anthropic.reasoning_metadata"},
	"generatecontent": {"google", "google.reasoning_metadata"},
	"responses":       {"openai", "openai.responses.reasoning_metadata"},
}

// rmeta is the union of the three metadata types' fields.
type rmeta struct {
	Signature    string   `json:"signature,omitzero"`
	RedactedData string   `json:"redacted_data,omitzero"`
	ToolID       string   `json:"tool_id,omitzero"`
	ItemID       string   `json:"item_id,omitzero"`
	Encrypted    *string  `json:"encrypted_content,omitzero"`
	Summary      []string `json:"summary,omitzero"`
}

// carrier holds the v2 part a v1 content came from.
type carrier struct{ P v2.Part }

func (*carrier) Options() {}

func (c carrier) MarshalJSON() ([]byte, error) { return v1.MarshalProviderType(carrierType, c.P) }

func (c *carrier) UnmarshalJSON(b []byte) error { return v1.UnmarshalProviderType(b, &c.P) }

func init() {
	v1.RegisterProviderType(carrierType, func(b []byte) (v1.ProviderOptionsData, error) {
		var c carrier
		return &c, c.UnmarshalJSON(b)
	})
}

// payload returns the data of the option of type typ under any key.
func payload(opts map[string]v1.ProviderOptionsData, typ string) (json.RawMessage, bool) {
	for _, o := range opts {
		if o == nil {
			continue
		}
		b, err := json.Marshal(o)
		var e struct {
			Type string
			Data json.RawMessage
		}
		if err == nil && json.Unmarshal(b, &e) == nil && e.Type == typ {
			return e.Data, true
		}
	}
	return nil, false
}

// cacheIn is the cache hint of v1 options: Anthropic's cache_control,
// which every v1 provider that caches reads.
func cacheIn(opts map[string]v1.ProviderOptionsData) *v2.CacheHint {
	if _, ok := payload(opts, "anthropic.cache_control_options"); ok {
		return &v2.CacheHint{}
	}
	return nil
}

// reasoningIn converts v1 reasoning that has no carrier, producing it for
// model since v1 replayed it to whichever model came next.
func reasoningIn(text string, opts map[string]v1.ProviderOptionsData, model string) v2.Part {
	r := &v2.Reasoning{Text: text, Producer: v2.ProducerOf("chatcompletions", model)}
	for api, t := range reasoningTypes {
		b, ok := payload(opts, t.typ)
		if !ok {
			continue
		}
		var m rmeta
		if json.Unmarshal(b, &m) != nil {
			continue
		}
		r.Producer = v2.ProducerOf(api, model)
		switch api {
		case "messages":
			r.Signature, r.Encrypted = nonEmpty(m.Signature), nonEmpty(m.RedactedData)
		case "generatecontent":
			r.Signature, _ = base64.StdEncoding.DecodeString(m.Signature)
			r.ID = m.ToolID
		case "responses":
			r.ID = m.ItemID
			if m.Encrypted != nil {
				r.Encrypted = nonEmpty(*m.Encrypted)
			}
		}
	}
	return v2.Part{Kind: v2.PartReasoning, Reasoning: r}
}

func nonEmpty(s string) []byte {
	if s == "" {
		return nil
	}
	return []byte(s)
}

// metaOut is the v1 metadata of a reasoning or provider part.
func metaOut(p *v2.Part) v1.ProviderMetadata {
	meta := v1.ProviderMetadata{carrierKey: &carrier{*p}}
	if p.Kind != v2.PartReasoning {
		return meta
	}
	r := p.Reasoning
	api, _, _ := strings.Cut(r.Producer, ":")
	t, ok := reasoningTypes[api]
	if !ok {
		return meta
	}
	var m rmeta
	switch api {
	case "messages":
		m = rmeta{Signature: string(r.Signature), RedactedData: string(r.Encrypted)}
	case "generatecontent":
		m = rmeta{Signature: base64.StdEncoding.EncodeToString(r.Signature), ToolID: r.ID}
	case "responses":
		m = rmeta{ItemID: r.ID, Summary: []string{r.Text}}
		if len(r.Encrypted) > 0 {
			e := string(r.Encrypted)
			m.Encrypted = &e
		}
	}
	data, _ := json.Marshal(m)
	env, _ := json.Marshal(struct {
		Type string          `json:"type"`
		Data json.RawMessage `json:"data"`
	}{t.typ, data})
	if typed, err := v1.UnmarshalProviderMetadata(map[string]json.RawMessage{t.key: env}); err == nil {
		meta[t.key] = typed[t.key]
	}
	return meta
}
