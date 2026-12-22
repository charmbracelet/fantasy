// Package responses speaks the OpenAI Responses API (POST /responses),
// as a client and as a server.
//
// The wire types mirror the API closely enough to encode a request and to
// decode a streamed or whole reply. Client implements fantasy.Model on top
// of them; an Adapter retargets it at hosts that reuse the payloads
// (Bedrock, the ChatGPT Codex backend). A server speaks the API with
// DecodeRequest, WriteStream, WriteResponse and WriteError.
//
// History is replayed statelessly: Store defaults to false, reasoning
// comes back as encrypted_content (requested with include
// "reasoning.encrypted_content" whenever Request.Reasoning is set) in
// fantasy.Reasoning.Encrypted, and a reasoning item's id travels in
// fantasy.Reasoning.ID.
package responses

import "encoding/json/jsontext"

// API is the name this package uses in fantasy.Error.API, Option.API and
// Reasoning.Producer.
const API = "responses"

// Item types.
const (
	ItemMessage            = "message"
	ItemFunctionCall       = "function_call"
	ItemFunctionCallOutput = "function_call_output"
	ItemReasoning          = "reasoning"
	ItemReference          = "item_reference"
	ItemWebSearchCall      = "web_search_call"
)

// Content part types.
const (
	PartInputText     = "input_text"
	PartInputImage    = "input_image"
	PartInputFile     = "input_file"
	PartOutputText    = "output_text"
	PartRefusal       = "refusal"
	PartSummaryText   = "summary_text"
	PartReasoningText = "reasoning_text"
)

// Stream event types.
const (
	EventCreated          = "response.created"
	EventInProgress       = "response.in_progress"
	EventQueued           = "response.queued"
	EventCompleted        = "response.completed"
	EventIncomplete       = "response.incomplete"
	EventFailed           = "response.failed"
	EventItemAdded        = "response.output_item.added"
	EventItemDone         = "response.output_item.done"
	EventContentPartAdded = "response.content_part.added"
	EventContentPartDone  = "response.content_part.done"
	EventTextDelta        = "response.output_text.delta"
	EventTextDone         = "response.output_text.done"
	// EventAnnotationAdded carries Annotation: a url_citation, file_citation
	// or container_file_citation for the text part ContentIndex.
	EventAnnotationAdded    = "response.output_text.annotation.added"
	EventRefusalDelta       = "response.refusal.delta"
	EventRefusalDone        = "response.refusal.done"
	EventArgumentsDelta     = "response.function_call_arguments.delta"
	EventArgumentsDone      = "response.function_call_arguments.done"
	EventSummaryPartAdded   = "response.reasoning_summary_part.added"
	EventSummaryPartDone    = "response.reasoning_summary_part.done"
	EventSummaryTextDelta   = "response.reasoning_summary_text.delta"
	EventSummaryTextDone    = "response.reasoning_summary_text.done"
	EventReasoningTextDelta = "response.reasoning_text.delta"
	EventReasoningTextDone  = "response.reasoning_text.done"
	EventError              = "error"
)

// includeEncryptedReasoning asks for reasoning items' encrypted_content,
// which stateless (store false) replay needs.
const includeEncryptedReasoning = "reasoning.encrypted_content"

// Request is the body of POST /responses. Its JSON encoding is
// hand-written (MarshalJSONTo); decoding uses the struct tags.
type Request struct {
	Model              string      `json:"model,omitzero"`
	Instructions       string      `json:"instructions,omitzero"`
	Input              []Item      `json:"input"`
	Tools              []Tool      `json:"tools,omitzero"`
	ToolChoice         *ToolChoice `json:"tool_choice,omitzero"`
	ParallelToolCalls  *bool       `json:"parallel_tool_calls,omitzero"`
	MaxOutputTokens    int         `json:"max_output_tokens,omitzero"`
	MaxToolCalls       int         `json:"max_tool_calls,omitzero"`
	Temperature        *float64    `json:"temperature,omitzero"`
	TopP               *float64    `json:"top_p,omitzero"`
	Reasoning          *Reasoning  `json:"reasoning,omitzero"`
	Text               *Text       `json:"text,omitzero"`
	Include            []string    `json:"include,omitzero"`
	Store              *bool       `json:"store,omitzero"`
	PreviousResponseID string      `json:"previous_response_id,omitzero"`
	User               string      `json:"user,omitzero"`
	SafetyIdentifier   string      `json:"safety_identifier,omitzero"`
	PromptCacheKey     string      `json:"prompt_cache_key,omitzero"`
	ServiceTier        string      `json:"service_tier,omitzero"`
	Stream             bool        `json:"stream,omitzero"`
	// Extra holds members this package does not model.
	// A key naming a modeled member replaces it; a nil or empty value
	// deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
}

// Item is one input or output item; Type selects which fields apply.
// Items of a type this package does not model (web_search_call, ...) keep
// their JSON in Raw and are written back verbatim.
type Item struct {
	Type string `json:"type,omitzero"` // empty with a Role is an easy input message
	ID   string `json:"id,omitzero"`

	// message
	Role    string  `json:"role,omitzero"`
	Content Content `json:"content,omitzero"` // also reasoning text (gpt-oss)
	Status  string  `json:"status,omitzero"`

	// function_call, function_call_output
	CallID    string  `json:"call_id,omitzero"`
	Name      string  `json:"name,omitzero"`
	Arguments string  `json:"arguments,omitzero"`
	Output    Content `json:"output,omitzero"`

	// reasoning; Summary is always written for reasoning items.
	Summary          []ContentPart `json:"summary,omitzero"`
	EncryptedContent string        `json:"encrypted_content,omitzero"`

	// Extra: a key naming a modeled member replaces it; a nil or empty value deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
	Raw   jsontext.Value            `json:"-"`
}

// Content is a string (Text) or, when Parts is non-nil, a list of parts.
type Content struct {
	Text  string
	Parts []ContentPart
}

// IsZero reports whether c is absent, so omitzero drops it.
func (c Content) IsZero() bool { return c.Text == "" && c.Parts == nil }

// String joins the text of c.
func (c Content) String() string {
	if c.Parts == nil {
		return c.Text
	}
	var b []byte
	for _, p := range c.Parts {
		b = append(b, p.Text...)
		b = append(b, p.Refusal...)
	}
	return string(b)
}

// ContentPart is one element of a content, summary or output list.
type ContentPart struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitzero"`
	Refusal  string `json:"refusal,omitzero"`
	ImageURL string `json:"image_url,omitzero"`
	Detail   string `json:"detail,omitzero"`
	FileID   string `json:"file_id,omitzero"`
	FileData string `json:"file_data,omitzero"`
	FileURL  string `json:"file_url,omitzero"`
	Filename string `json:"filename,omitzero"`
	// Annotations are an output_text part's, as the API sent the array
	// (replies only: request encoding never writes them).
	Annotations jsontext.Value `json:"annotations,omitzero"`
	// Extra: a key naming a modeled member replaces it; a nil or empty value deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
}

// Tool is a function tool, or a built-in tool (web_search, ...) when Type
// is not "function"; built-in settings go in Extra.
type Tool struct {
	Type        string         `json:"type"`
	Name        string         `json:"name,omitzero"`
	Description string         `json:"description,omitzero"`
	Parameters  jsontext.Value `json:"parameters,omitzero"`
	Strict      *bool          `json:"strict,omitzero"`
	// Extra: a key naming a modeled member replaces it; a nil or empty value deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
}

// ToolChoice is a mode ("auto", "none", "required"), a function by Name,
// or a built-in tool by Type. On the wire a mode is a bare string.
type ToolChoice struct {
	Mode string
	Type string // built-in tool type, e.g. web_search
	Name string // function name
}

// Reasoning configures reasoning models.
type Reasoning struct {
	Effort  string `json:"effort,omitzero"`  // none | minimal | low | medium | high | xhigh
	Summary string `json:"summary,omitzero"` // auto | concise | detailed
}

// Text configures the text output.
type Text struct {
	Format    *Format `json:"format,omitzero"`
	Verbosity string  `json:"verbosity,omitzero"`
}

// Format constrains the output; Type is text, json_object or json_schema.
type Format struct {
	Type        string         `json:"type"`
	Name        string         `json:"name,omitzero"`
	Description string         `json:"description,omitzero"`
	Schema      jsontext.Value `json:"schema,omitzero"`
	Strict      *bool          `json:"strict,omitzero"`
}

// Response is a whole reply, and the response object in lifecycle events.
type Response struct {
	ID                string            `json:"id"`
	Object            string            `json:"object,omitzero"`
	Model             string            `json:"model"`
	Status            string            `json:"status,omitzero"` // completed | incomplete | failed | in_progress
	Output            []Item            `json:"output"`
	Usage             Usage             `json:"usage,omitzero"`
	Error             ErrorBody         `json:"error,omitzero"`
	IncompleteDetails IncompleteDetails `json:"incomplete_details,omitzero"`
	ServiceTier       string            `json:"service_tier,omitzero"`
	// Extra: a key naming a modeled member replaces it; a nil or empty value deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
	// infoExtra holds the bounded top-level response members for
	// ResponseInfo.Extra, including service_tier and incomplete_details as
	// sent; it is filled only when Request.CaptureExtra is set, on both the
	// stream and whole-reply paths.
	infoExtra map[string]jsontext.Value
}

// IncompleteDetails says why a response stopped early.
type IncompleteDetails struct {
	Reason string `json:"reason,omitzero"` // max_output_tokens | content_filter
}

// Usage counts tokens. InputTokens includes cached tokens; OutputTokens
// includes reasoning tokens.
type Usage struct {
	InputTokens         int64               `json:"input_tokens"`
	InputTokensDetails  InputTokensDetails  `json:"input_tokens_details,omitzero"`
	OutputTokens        int64               `json:"output_tokens"`
	OutputTokensDetails OutputTokensDetails `json:"output_tokens_details,omitzero"`
	TotalTokens         int64               `json:"total_tokens,omitzero"`
}

// InputTokensDetails breaks down InputTokens.
type InputTokensDetails struct {
	CachedTokens int64 `json:"cached_tokens,omitzero"`
	// CacheWriteTokens is reported by Bedrock.
	CacheWriteTokens int64 `json:"cache_write_tokens,omitzero"`
}

// OutputTokensDetails breaks down OutputTokens.
type OutputTokensDetails struct {
	ReasoningTokens int64 `json:"reasoning_tokens,omitzero"`
}

// StreamEvent is one SSE payload. Fields are values so the decoder can
// reuse one StreamEvent for every event. Members the client does not use
// are skipped: sequence_number, item_id, logprobs, obfuscation, and the
// full text repeated by *.done events, which output_item.done carries too.
type StreamEvent struct {
	Type         string
	OutputIndex  int
	ContentIndex int
	SummaryIndex int
	Delta        string
	Item         Item     // output_item.added, output_item.done
	Response     Response // lifecycle events; Output is not decoded
	// Annotation is output_text.annotation.added's, for AnnotationIndex
	// of content part ContentIndex, as the API sent the object.
	Annotation      jsontext.Value
	AnnotationIndex int
	// Error is the error event's body, sent flat or nested under "error".
	Error  ErrorBody
	failed bool // an error member that is not null was read
}

// ErrorResponse is the body of a failed request.
type ErrorResponse struct {
	Error ErrorBody `json:"error"`
}

// ErrorBody describes a failure.
type ErrorBody struct {
	Type    string `json:"type,omitzero"`
	Code    string `json:"code,omitzero"`
	Message string `json:"message,omitzero"`
	Param   string `json:"param,omitzero"`
	// ResetsInSeconds is sent with the Codex backend's usage_limit_reached.
	ResetsInSeconds int64 `json:"resets_in_seconds,omitzero"`
}
