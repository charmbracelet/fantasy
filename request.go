package fantasy

import (
	"encoding/json/jsontext"
	"net/http"
)

// Request is one call to a model. It is plain data; middleware may copy
// and edit it.
type Request struct {
	Model      string
	System     []Part
	Messages   []Message
	Tools      []ToolSpec
	ToolChoice ToolChoice
	MaxTokens  int

	Temperature *float64
	TopP        *float64
	TopK        *int
	Stop        []string

	Reasoning *ReasoningConfig
	Output    *OutputSchema

	// Options holds typed, API-specific settings, e.g. *messages.Options.
	Options []Option
	// Headers are sent with the HTTP request.
	Headers http.Header
	// Extra holds top-level body fields the target API does not model.
	Extra map[string]jsontext.Value
}

// ToolSpec describes a tool to the model. Schema is a complete JSON
// Schema for the input object; fantasy never mutates it.
type ToolSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitzero"`
	Schema      jsontext.Value `json:"schema"`
	// Cache marks the end of a cacheable prefix after this tool.
	Cache *CacheHint `json:"cache,omitzero"`
}

// ToolChoiceMode says how the model may use tools.
type ToolChoiceMode uint8

const (
	ToolAuto     ToolChoiceMode = iota // the model decides
	ToolNone                           // no tool calls
	ToolRequired                       // at least one tool call
	ToolNamed                          // call the tool in ToolChoice.Name
)

type ToolChoice struct {
	Mode ToolChoiceMode
	Name string
}

// Effort is a provider-neutral reasoning level. Each API maps it to its
// own scale.
type Effort uint8

const (
	EffortDefault Effort = iota
	EffortNone
	EffortMinimal
	EffortLow
	EffortMedium
	EffortHigh
	EffortMax
)

// ReasoningConfig asks the model to think. Budget, when set, is a token
// budget for APIs that take one; others derive it from Effort.
type ReasoningConfig struct {
	Effort Effort
	Budget int
}

// OutputSchema asks for a JSON response matching Schema.
type OutputSchema struct {
	Name   string
	Schema jsontext.Value
}

// Option is a typed, API-specific request setting. API names the wire
// API that reads it ("chatcompletions", "messages", ...).
type Option interface {
	API() string
}

// OptionFor returns the first option of type T in r.
func OptionFor[T Option](r *Request) (T, bool) {
	for _, o := range r.Options {
		if t, ok := o.(T); ok {
			return t, true
		}
	}
	var zero T
	return zero, false
}
