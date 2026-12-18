package fantasy

import (
	"encoding/json/jsontext"
	"fmt"
	"strings"
	"time"
)

// Role is who wrote a message. The zero Role means unknown: it is what a
// role name this version does not know decodes to. Drop such messages
// before replaying history; what an encoder does with them (treat them
// as user input, or fail) is not promised.
type Role uint8

const (
	RoleUser Role = iota + 1
	RoleAssistant
	RoleTool
)

var roleNames = [...]string{RoleUser: "user", RoleAssistant: "assistant", RoleTool: "tool"}

func (r Role) String() string {
	if int(r) < len(roleNames) && roleNames[r] != "" {
		return roleNames[r]
	}
	return fmt.Sprintf("Role(%d)", r)
}

// MarshalText writes the role's name. The zero Role, which is what an
// unknown name decodes to, is written as ""; any other value without a
// name is an error.
func (r Role) MarshalText() ([]byte, error) { return marshalName(roleNames[:], uint8(r), "role") }

// UnmarshalText reads a role name. A name this version does not know
// decodes to the zero Role rather than failing, so history written by a
// newer fantasy still loads.
func (r *Role) UnmarshalText(b []byte) error {
	*r = Role(unmarshalName(roleNames[:], b))
	return nil
}

// Message is one turn of a conversation. It is plain data: it round-trips
// through JSON and is safe to persist.
type Message struct {
	Role  Role   `json:"role"`
	Parts []Part `json:"parts"`
}

// Text joins the text parts of m.
func (m Message) Text() string {
	var b strings.Builder
	for _, p := range m.Parts {
		if p.Kind == PartText {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

// ToolCalls returns the tool calls in m.
func (m Message) ToolCalls() []ToolCall {
	var calls []ToolCall
	for _, p := range m.Parts {
		if p.Kind == PartToolCall {
			calls = append(calls, *p.ToolCall)
		}
	}
	return calls
}

// User returns a user message with one text part.
func User(text string) Message {
	return Message{Role: RoleUser, Parts: []Part{TextPart(text)}}
}

// Assistant returns an assistant message with one text part.
func Assistant(text string) Message {
	return Message{Role: RoleAssistant, Parts: []Part{TextPart(text)}}
}

// PartKind says which field of a Part is set. The zero PartKind means
// unknown, what a kind name this version does not know decodes to.
type PartKind uint8

const (
	PartText PartKind = iota + 1
	PartReasoning
	PartFile
	PartToolCall
	PartToolResult
	PartProvider
)

var partKindNames = [...]string{
	PartText:       "text",
	PartReasoning:  "reasoning",
	PartFile:       "file",
	PartToolCall:   "tool_call",
	PartToolResult: "tool_result",
	PartProvider:   "provider",
}

func (k PartKind) String() string {
	if int(k) < len(partKindNames) && partKindNames[k] != "" {
		return partKindNames[k]
	}
	return fmt.Sprintf("PartKind(%d)", k)
}

// MarshalText writes the kind's name. The zero PartKind, which is what
// an unknown name decodes to, is written as ""; any other value without a
// name is an error.
func (k PartKind) MarshalText() ([]byte, error) {
	return marshalName(partKindNames[:], uint8(k), "part kind")
}

// UnmarshalText reads a kind name. A name this version does not know
// decodes to the zero PartKind rather than failing, so history written by
// a newer fantasy still loads. Drop parts of kind zero before replaying
// them: encoders may skip them or fail.
func (k *PartKind) UnmarshalText(b []byte) error {
	*k = PartKind(unmarshalName(partKindNames[:], b))
	return nil
}

// Part is one piece of a message: input, output and history all use it.
// Kind says which of the other fields is meaningful. Text is used by
// PartText; the pointer fields by their matching kinds.
type Part struct {
	Kind       PartKind    `json:"kind"`
	Text       string      `json:"text,omitzero"`
	Reasoning  *Reasoning  `json:"reasoning,omitzero"`
	File       *File       `json:"file,omitzero"`
	ToolCall   *ToolCall   `json:"tool_call,omitzero"`
	ToolResult *ToolResult `json:"tool_result,omitzero"`
	Provider   *Provider   `json:"provider,omitzero"`
	// Cache marks the end of a cacheable prefix. APIs without explicit
	// cache breakpoints ignore it.
	Cache *CacheHint `json:"cache,omitzero"`
}

// TextPart returns a text part.
func TextPart(text string) Part { return Part{Kind: PartText, Text: text} }

// FilePart returns a file part holding data.
func FilePart(mediaType string, data []byte) Part {
	return Part{Kind: PartFile, File: &File{MediaType: mediaType, Data: data}}
}

// ToolCallPart returns a tool call part.
func ToolCallPart(c ToolCall) Part { return Part{Kind: PartToolCall, ToolCall: &c} }

// ToolResultPart returns a tool result part.
func ToolResultPart(r ToolResult) Part { return Part{Kind: PartToolResult, ToolResult: &r} }

// Reasoning is model thinking. Signature and Encrypted are bytes defined
// by their producer: fantasy stores and replays them as is, never parses
// them, and only the model that produced them accepts them back.
type Reasoning struct {
	Text      string `json:"text,omitzero"`
	Signature []byte `json:"signature,omitzero"` // Anthropic thinking signature, Gemini thought signature
	Encrypted []byte `json:"encrypted,omitzero"` // Anthropic redacted thinking, OpenAI encrypted content
	// ID is the API's identifier for the reasoning item (OpenAI rs_…), kept
	// so it can be replayed; it is not a credential.
	ID string `json:"id,omitzero"`
	// Producer identifies who made Signature and Encrypted, as
	// ProducerOf(api, model). Apps may append "#tag" (instance, credential).
	Producer string `json:"producer,omitzero"`
}

// ProducerOf returns the Producer value for reasoning from api and model.
func ProducerOf(api, model string) string { return api + ":" + model }

// From reports whether r was produced by api and, unless model is empty,
// that model. A "#tag" suffix on Producer is ignored.
func (r *Reasoning) From(api, model string) bool { return producedBy(r.Producer, api, model) }

// From reports whether p was produced by api and, unless model is empty,
// that model. A "#tag" suffix on Producer is ignored.
func (p *Provider) From(api, model string) bool { return producedBy(p.Producer, api, model) }

func producedBy(producer, api, model string) bool {
	p, _, _ := strings.Cut(producer, "#")
	a, m, ok := strings.Cut(p, ":")
	return ok && a == api && (model == "" || m == model)
}

// File is media: Data inline, or a URL the API can fetch.
type File struct {
	MediaType string `json:"media_type"`
	Name      string `json:"name,omitzero"`
	Data      []byte `json:"data,omitzero"`
	URL       string `json:"url,omitzero"`
}

// ToolCall is a model's request to run a tool. Input is always valid JSON:
// when the model's arguments do not parse, Input holds them as a JSON
// string and Invalid is set, so the call is never run.
type ToolCall struct {
	ID      string         `json:"id"`
	Name    string         `json:"name"`
	Input   jsontext.Value `json:"input"`
	Invalid bool           `json:"invalid,omitzero"`
}

// ToolResult answers a ToolCall. Parts holds text and file parts.
type ToolResult struct {
	CallID  string `json:"call_id"`
	Name    string `json:"name"`
	Parts   []Part `json:"parts"`
	IsError bool   `json:"is_error,omitzero"`
}

// Provider is an API-specific block fantasy does not model, such as a web
// search result. It is replayed verbatim to the same API and model
// (Producer) and dropped elsewhere.
type Provider struct {
	Producer string         `json:"producer"`
	Type     string         `json:"type"`
	Data     jsontext.Value `json:"data"`
}

// CacheHint marks a cache breakpoint. A zero TTL means the API default.
// In JSON the TTL is a duration string, {"ttl":"1h0m0s"}, under both
// encoding/json and encoding/json/v2 (see cachehint.go).
type CacheHint struct {
	TTL time.Duration
}

// marshalName writes names[v]. Index 0 is the zero value, the one used
// for unknown names, and is written even when its name is "".
func marshalName(names []string, v uint8, what string) ([]byte, error) {
	if v == 0 || int(v) < len(names) && names[v] != "" {
		return []byte(names[v]), nil
	}
	return nil, fmt.Errorf("fantasy: invalid %s %d", what, v)
}

// unmarshalName returns the index of b in names, or 0 when b is unknown.
func unmarshalName(names []string, b []byte) uint8 {
	for i, n := range names {
		if n != "" && n == string(b) {
			return uint8(i)
		}
	}
	return 0
}
