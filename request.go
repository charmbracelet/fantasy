package fantasy

import (
	"encoding/json/jsontext"
	"maps"
	"net/http"
	"slices"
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
	// Header is sent with the HTTP request.
	Header http.Header
	// Extra holds top-level body fields the target API does not model.
	Extra map[string]jsontext.Value

	// EncodeCache, when set, lets the encoder reuse what it encoded for
	// the previous request with the same cache: see EncodeCache. It
	// never changes the bytes sent. Clone shares it.
	EncodeCache *EncodeCache
}

// Clone returns a copy of r that middleware can edit without touching
// r: the slices, maps and pointed-to settings r holds are copied one
// level deep. What they point to is shared: the Parts of each Message,
// tool schemas and Extra maps, Extra values and Options. Replace those
// rather than editing them in place.
func (r *Request) Clone() *Request {
	if r == nil {
		return nil
	}
	c := *r
	c.System = slices.Clone(r.System)
	c.Messages = slices.Clone(r.Messages)
	c.Tools = slices.Clone(r.Tools)
	c.Stop = slices.Clone(r.Stop)
	c.Options = slices.Clone(r.Options)
	c.Header = r.Header.Clone()
	c.Extra = maps.Clone(r.Extra)
	c.Temperature = clonePtr(r.Temperature)
	c.TopP = clonePtr(r.TopP)
	c.TopK = clonePtr(r.TopK)
	c.Reasoning = clonePtr(r.Reasoning)
	c.Output = clonePtr(r.Output)
	return &c
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// ToolSpec describes a tool to the model. Schema is a complete JSON
// Schema for the input object; fantasy never mutates it.
type ToolSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitzero"`
	Schema      jsontext.Value `json:"schema"`
	// Cache marks the end of a cacheable prefix after this tool.
	Cache *CacheHint `json:"cache,omitzero"`
	// Extra holds members merged into this tool's object on the wire,
	// replacing modeled members of the same name: the outer tool object
	// in chatcompletions, responses and messages, the toolSpec in
	// converse and the function declaration in generatecontent.
	Extra map[string]jsontext.Value `json:"extra,omitzero"`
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
	EffortXHigh // between high and max: "xhigh" where the API has it, else the nearest level
	EffortMax   // the API's highest level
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

// Option is a typed, API-specific request setting. Each api package, and
// each adapter with settings of its own, defines one Options type. A
// Request may carry several, one per API, so the same request can go to
// any of those models; an encoder takes its own type with OptionFor and
// ignores every other Option, including all whose API differs from its
// own.
//
// API is the interface's marker method: it keeps arbitrary values out of
// Request.Options and names the wire API or adapter that reads the option
// ("chatcompletions", "messages", "openrouter", ...) for middleware and
// logging. Encoders do not call it; they match the Go type.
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
