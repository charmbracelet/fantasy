package fantasy

import (
	"encoding/json/jsontext"
	"fmt"
	"net/http"
	"reflect"
	"slices"
)

// Request is one call to a model. It is plain data; middleware may copy
// and edit it.
type Request struct {
	// Model names the model to call. Every api package sends it as the API
	// requires; a custom Model may ignore it.
	Model string
	// System holds instructions sent apart from Messages.
	System   []Part
	Messages []Message
	Tools    []ToolSpec
	// ToolChoice says whether the model may use Tools.
	ToolChoice ToolChoice
	// MaxTokens caps the reply's tokens; 0 means the API's default. The
	// Messages API has none and requires the field, so it sends 4096 when
	// this is 0, or the reasoning budget plus 4096 when reasoning asks
	// for a budget of 4096 or more. A negative value is invalid.
	MaxTokens int

	Temperature *float64
	TopP        *float64
	TopK        *int
	// Stop holds sequences that end the reply. No empty string is valid.
	Stop []string

	// ParallelToolCalls says whether the model may ask for several tool
	// calls in one reply; nil leaves it to the API, which usually allows
	// it. Chat Completions and Responses send it as parallel_tool_calls;
	// Messages has only a switch to turn it off, so there true is the same
	// as nil. generateContent and Converse have no such setting and
	// ignore it, as does Messages on Bedrock.
	ParallelToolCalls *bool

	Reasoning *ReasoningConfig
	// Output, when set, asks for a JSON reply matching Schema; Schema is
	// required.
	Output *OutputSchema

	// Options holds typed, API-specific settings, e.g. *messages.Options.
	// A request holds at most one option per Go type: use SetOption to add
	// or replace one, and OptionFor to read it. An Option value, often a
	// pointer, is shared by clones: treat it as read-only or replace it.
	//
	// Body members an API's Options do not model go in that Options' own
	// Extra, never on the Request: a member of one wire format means
	// something else, or nothing, in another.
	Options []Option
	// Header is sent with the HTTP request.
	Header http.Header

	// CaptureExtra copies response-level members that no typed field
	// carries into ResponseInfo.Extra. It is off by default because every
	// response that reports such members costs allocations to capture them.
	CaptureExtra bool

	// EncodeCache, when set, lets the encoder reuse what it encoded for
	// the previous request with the same cache: see EncodeCache. It
	// never changes the bytes sent. Clone shares it.
	EncodeCache *EncodeCache
}

// Clone returns a copy of r that middleware can edit without touching
// r. Everything r holds is copied, however deep: the slices and the values
// they point to (Parts, tool schemas, ToolSpec.Extra values, Header), so
// editing a Part or a schema byte of the copy leaves r alone.
//
// Two things are shared and must be treated as read-only, or replaced
// rather than edited in place: each Option value (which may be a pointer)
// and EncodeCache (safe for concurrent use; it never changes the bytes
// sent). Clone of nil is nil.
func (r *Request) Clone() *Request {
	if r == nil {
		return nil
	}
	c := *r
	c.System = cloneParts(r.System)
	if r.Messages != nil {
		c.Messages = make([]Message, len(r.Messages))
		for i := range r.Messages {
			c.Messages[i] = r.Messages[i]
			c.Messages[i].Parts = cloneParts(r.Messages[i].Parts)
		}
	}
	if r.Tools != nil {
		c.Tools = make([]ToolSpec, len(r.Tools))
		for i := range r.Tools {
			c.Tools[i] = r.Tools[i]
			t := &c.Tools[i]
			t.Schema = slices.Clone(t.Schema)
			t.Extra = cloneValues(t.Extra)
			t.Cache = clonePtr(t.Cache)
		}
	}
	c.Stop = slices.Clone(r.Stop)
	c.Options = slices.Clone(r.Options)
	c.Header = r.Header.Clone()
	c.Temperature = clonePtr(r.Temperature)
	c.TopP = clonePtr(r.TopP)
	c.TopK = clonePtr(r.TopK)
	c.ParallelToolCalls = clonePtr(r.ParallelToolCalls)
	c.Reasoning = clonePtr(r.Reasoning)
	if r.Output != nil {
		o := *r.Output
		o.Schema = slices.Clone(o.Schema)
		c.Output = &o
	}
	return &c
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// cloneValues copies a map of JSON values, their bytes included.
func cloneValues(m map[string]jsontext.Value) map[string]jsontext.Value {
	if m == nil {
		return nil
	}
	c := make(map[string]jsontext.Value, len(m))
	for k, v := range m {
		c[k] = slices.Clone(v)
	}
	return c
}

// cloneParts copies parts and everything they point to, however nested.
func cloneParts(parts []Part) []Part {
	if parts == nil {
		return nil
	}
	c := make([]Part, len(parts))
	for i, p := range parts {
		c[i] = clonePart(p)
	}
	return c
}

func clonePart(p Part) Part {
	if p.Reasoning != nil {
		r := *p.Reasoning
		r.Signature = slices.Clone(r.Signature)
		r.Encrypted = slices.Clone(r.Encrypted)
		p.Reasoning = &r
	}
	if p.File != nil {
		f := *p.File
		f.Data = slices.Clone(f.Data)
		p.File = &f
	}
	if p.ToolCall != nil {
		c := *p.ToolCall
		c.Input = slices.Clone(c.Input)
		p.ToolCall = &c
	}
	if p.ToolResult != nil {
		r := *p.ToolResult
		r.Parts = cloneParts(r.Parts)
		p.ToolResult = &r
	}
	if p.Provider != nil {
		v := *p.Provider
		v.Data = slices.Clone(v.Data)
		p.Provider = &v
	}
	if p.Annotations != nil {
		// Raw bytes included: editing one of the copy leaves r alone.
		p.Annotations = slices.Clone(p.Annotations)
		for i := range p.Annotations {
			p.Annotations[i].Raw = slices.Clone(p.Annotations[i].Raw)
		}
	}
	p.Cache = clonePtr(p.Cache)
	return p
}

// Validate reports request fields no API can use: a negative MaxTokens,
// an Output without a Schema, a Stop sequence that is the empty string, or
// a Reasoning that turns thinking off (EffortNone) and still gives it a
// Budget. It returns the first problem it finds, as an ErrInvalidRequest
// Error.
//
// It does not require a Model, Messages or Tools: middleware may fill them
// in after the check, and a custom Model may ignore them. Call it on a
// request just before it reaches an API client, when none of that applies.
func (r *Request) Validate() error {
	if r == nil {
		return nil
	}
	if r.MaxTokens < 0 {
		return &Error{Kind: ErrInvalidRequest, Param: "max_tokens", Message: "MaxTokens is negative"}
	}
	if r.Output != nil && len(r.Output.Schema) == 0 {
		return &Error{Kind: ErrInvalidRequest, Param: "output.schema", Message: "Output has no Schema"}
	}
	for _, s := range r.Stop {
		if s == "" {
			return &Error{Kind: ErrInvalidRequest, Param: "stop", Message: "Stop holds an empty string"}
		}
	}
	if rc := r.Reasoning; rc != nil && rc.Effort == EffortNone && rc.Budget != 0 {
		return &Error{Kind: ErrInvalidRequest, Param: "reasoning", Message: "Reasoning has a Budget with EffortNone"}
	}
	return nil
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

// The tool choice modes.
const (
	ToolAuto     ToolChoiceMode = iota // the model decides
	ToolNone                           // no tool calls
	ToolRequired                       // at least one tool call
	ToolNamed                          // call the tool in ToolChoice.Name
)

var toolChoiceNames = [...]string{ToolAuto: "auto", ToolNone: "none", ToolRequired: "required", ToolNamed: "named"}

func (m ToolChoiceMode) String() string {
	return nameOf(toolChoiceNames[:], uint8(m), "ToolChoiceMode")
}

// ToolChoice says whether the model may, must or must not call tools. The
// zero value leaves it to the model. Name is the tool to call with ToolNamed.
type ToolChoice struct {
	Mode ToolChoiceMode
	Name string
}

// Effort is a provider-neutral reasoning level. Each API maps it to its
// own scale. As text (MarshalText, UnmarshalText) a level is its name and
// EffortAuto is "".
type Effort uint8

// The reasoning levels, lowest first.
const (
	EffortAuto Effort = iota // think, at a level the model or its API chooses
	EffortNone               // do not think
	EffortMinimal
	EffortLow
	EffortMedium
	EffortHigh
	EffortXHigh // between high and max: "xhigh" where the API has it, else the nearest level
	EffortMax   // the API's highest level
)

var effortNames = [...]string{
	EffortNone:    "none",
	EffortMinimal: "minimal",
	EffortLow:     "low",
	EffortMedium:  "medium",
	EffortHigh:    "high",
	EffortXHigh:   "xhigh",
	EffortMax:     "max",
}

// String returns the level's name, "auto" for EffortAuto.
func (e Effort) String() string {
	if e == EffortAuto {
		return "auto"
	}
	return nameOf(effortNames[:], uint8(e), "Effort")
}

// MarshalText writes the level's name. EffortAuto, which has none, is
// written as ""; a value that is not a level is an error.
func (e Effort) MarshalText() ([]byte, error) {
	return marshalName(effortNames[:], uint8(e), "effort")
}

// UnmarshalText reads a level's name, or "" for EffortAuto. Any other name
// is an error and leaves e alone: unlike a Role, an effort is a setting,
// and guessing one would change what the caller asked for.
func (e *Effort) UnmarshalText(b []byte) error {
	v := Effort(unmarshalName(effortNames[:], b))
	if v == EffortAuto && len(b) > 0 {
		return fmt.Errorf("fantasy: unknown effort %q", b)
	}
	*e = v
	return nil
}

// ReasoningConfig asks the model to think. Budget, when set, is a token
// budget for APIs that take one; others derive it from Effort. A Budget
// with EffortNone contradicts itself and is rejected.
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

// SetOption adds o to r.Options, replacing any option of the same Go type:
// a request holds at most one option per type, and a second one appended
// by hand would silently never be read. A nil Option is ignored; a typed
// nil pointer replaces the option but is skipped by OptionFor.
func (r *Request) SetOption(o Option) {
	if o == nil {
		return
	}
	t := reflect.TypeOf(o)
	first := -1
	for i, e := range r.Options {
		if reflect.TypeOf(e) == t {
			first = i
			break
		}
	}
	if first < 0 {
		r.Options = append(r.Options, o)
		return
	}
	// Write into a fresh slice: r.Options may share its backing array
	// with another request. Later duplicates an append left behind are
	// dropped.
	out := make([]Option, 0, len(r.Options))
	for i, e := range r.Options {
		if i == first {
			out = append(out, o)
		} else if reflect.TypeOf(e) != t {
			out = append(out, e)
		}
	}
	r.Options = out
}

// OptionFor returns the first option of type T in r that is not a typed
// nil pointer, and whether there is one. A request holds at most one
// option per type; SetOption keeps that so.
func OptionFor[T Option](r *Request) (T, bool) {
	for _, o := range r.Options {
		if t, ok := o.(T); ok && !isNil(o) {
			return t, true
		}
	}
	var zero T
	return zero, false
}

// isNil reports whether o is a typed nil pointer, which an option stored
// as a nil *Options would be.
func isNil(o Option) bool {
	v := reflect.ValueOf(o)
	return v.Kind() == reflect.Pointer && v.IsNil()
}
