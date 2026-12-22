package v1compat

import (
	"bytes"
	"encoding/base64"
	"encoding/json/jsontext"
	"strings"

	v1 "charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"
	"charm.land/fantasy/providers/google"
	"charm.land/fantasy/providers/openai"
	v2 "charm.land/fantasy/v2"
)

// Reasoning crosses in two layers. The carrier layer is exact: each
// reasoning or provider part leaving v2 is stored whole (Producer too)
// under the "v1compat" key of the v1 metadata, and a v1 part that still has
// it returns to v2 unchanged (plus any cache hint), so gateway
// reasoning_details and provider blocks survive. A part whose reasoning
// text, or provider type or input, was edited since no longer matches its
// carrier and is converted from its v1 fields, so redactions hold; edited
// reasoning also loses its signature, encrypted content and id, which
// belong to the original text. Text and ordinary tool calls have no
// carrier. The typed layer is for callers that keep only v1's own
// metadata (Crush does): the 1:1 cases map to the types v1's providers
// use, so type assertions keep working, and map back as reasoning
// produced for the current model:
//
//	anthropic.ReasoningOptionMetadata        Signature, RedactedData <-> Signature, Encrypted (messages)
//	google.ReasoningMetadata                 Signature (base64), ToolID <-> Signature        (generatecontent)
//	openai.ResponsesReasoningMetadata        ItemID, EncryptedContent <-> ID, Encrypted      (responses)
//
// Metadata of more than one provider on one part resolves in that order.
// Google's ToolID is the id of the call a signature precedes, as in v1;
// v2 has no such field, so it does not come back.
//
// Lossy: OpenAI's Summary list is one text; reasoning of other APIs (chat
// completions, gateways, converse) has no v1 type and, without the
// carrier, returns as chat-completions reasoning text.
const (
	carrierKey  = "v1compat"
	carrierType = "v1compat.part"
)

// carrier holds the v2 part a v1 content came from.
type carrier struct{ P v2.Part }

func (*carrier) Options() {}

func (c carrier) MarshalJSON() ([]byte, error) { return v1.MarshalProviderType(carrierType, c.P) }

func (c *carrier) UnmarshalJSON(b []byte) error { return v1.UnmarshalProviderType(b, &c.P) }

// matches reports whether p still says what the carried part did. v1
// callers edit history (redaction, repaired arguments), and the edit must
// win over the stored original.
func (c *carrier) matches(p v1.MessagePart) bool {
	if c == nil {
		return false
	}
	switch {
	case c.P.Kind == v2.PartReasoning && c.P.Reasoning != nil:
		t, ok := v1.AsMessagePart[v1.ReasoningPart](p)
		return ok && t.Text == c.P.Reasoning.Text
	case c.P.Kind == v2.PartProvider && c.P.Provider != nil:
		t, ok := v1.AsMessagePart[v1.ToolCallPart](p)
		return ok && t.ProviderExecuted && t.ToolName == c.P.Provider.Type && sameJSON(t.Input, c.P.Provider.Data)
	}
	return false
}

// sameJSON compares a v1 input with carried data, which a trip through
// stored JSON may have compacted or escaped differently.
func sameJSON(a string, b jsontext.Value) bool {
	x, y := jsontext.Value(a), b.Clone()
	if x.Compact(jsontext.PreserveRawStrings(false)) != nil || y.Compact(jsontext.PreserveRawStrings(false)) != nil {
		return a == string(b)
	}
	return bytes.Equal(x, y)
}

// init registers the carrier with v1's provider registry. v1 decodes
// ProviderMetadata by type id and fails on one it does not know, so
// without this a v1 message holding a carrier could not be read back from
// JSON. The no-init rule belongs to the v2 core; this module links v1,
// whose providers all register this way.
func init() {
	v1.RegisterProviderType(carrierType, func(b []byte) (v1.ProviderOptionsData, error) {
		var c carrier
		return &c, c.UnmarshalJSON(b)
	})
}

// cacheIn is the cache hint of v1 options. v1's providers read one kind,
// Anthropic's cache control under the "anthropic" key, and only when it
// names a type.
func cacheIn(opts v1.ProviderOptions) *v2.CacheHint {
	if c, ok := opts[anthropic.Name].(*anthropic.ProviderCacheControlOptions); ok && c != nil && c.CacheControl.Type != "" {
		return &v2.CacheHint{}
	}
	return nil
}

// reasoning converts v1 reasoning that has no carrier, producing it for
// the current model since v1 replayed it to whichever model came next.
func (c *conv) reasoning(text string, opts v1.ProviderOptions) v2.Part {
	r := &v2.Reasoning{Text: text}
	api := "chatcompletions"
	if m, ok := opts[anthropic.Name].(*anthropic.ReasoningOptionMetadata); ok && m != nil {
		api, r.Signature, r.Encrypted = "messages", nonEmpty(m.Signature), nonEmpty(m.RedactedData)
	} else if m, ok := opts[google.Name].(*google.ReasoningMetadata); ok && m != nil {
		api = "generatecontent"
		// A partial signature would be rejected upstream: drop a bad one.
		if sig, err := base64.StdEncoding.DecodeString(m.Signature); err == nil {
			r.Signature = sig
		}
	} else if m, ok := opts[openai.Name].(*openai.ResponsesReasoningMetadata); ok && m != nil {
		api, r.ID = "responses", m.ItemID
		if m.EncryptedContent != nil {
			r.Encrypted = nonEmpty(*m.EncryptedContent)
		}
	}
	r.Producer = v2.ProducerOf(api, c.model)
	c.typed = append(c.typed, r)
	return v2.Part{Kind: v2.PartReasoning, Reasoning: r}
}

func nonEmpty(s string) []byte {
	if s == "" {
		return nil
	}
	return []byte(s)
}

// metaOut is the v1 metadata of a reasoning or provider part; toolID is
// the call a Gemini signature belongs to.
func metaOut(p *v2.Part, toolID string) v1.ProviderMetadata {
	meta := v1.ProviderMetadata{carrierKey: &carrier{*p}}
	if p.Kind != v2.PartReasoning {
		return meta
	}
	r := p.Reasoning
	api, _, _ := strings.Cut(r.Producer, ":")
	switch api {
	case "messages":
		if len(r.Signature)+len(r.Encrypted) > 0 {
			meta[anthropic.Name] = &anthropic.ReasoningOptionMetadata{Signature: string(r.Signature), RedactedData: string(r.Encrypted)}
		}
	case "generatecontent":
		meta[google.Name] = &google.ReasoningMetadata{Signature: base64.StdEncoding.EncodeToString(r.Signature), ToolID: toolID}
	case "responses":
		m := &openai.ResponsesReasoningMetadata{ItemID: r.ID, Summary: []string{r.Text}}
		if len(r.Encrypted) > 0 {
			e := string(r.Encrypted)
			m.EncryptedContent = &e
		}
		meta[openai.Name] = m
	}
	return meta
}
