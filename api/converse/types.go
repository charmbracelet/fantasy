// Package converse speaks the Amazon Bedrock Converse API (POST
// /model/{modelId}/converse and /converse-stream).
//
// The wire types are exported and follow the AWS JSON shapes: unions are
// structs whose members are mutually exclusive. Client implements
// fantasy.Model on top of them. Converse streams use AWS eventstream
// framing, which lives in adapters/bedrock; bedrock.NewConverse wires it in.
// Without an Adapter.Events hook the client calls the non-streaming
// /converse endpoint and replays the reply as a stream.
package converse

import (
	"encoding/json/jsontext"
)

// API is the name this package uses in fantasy.Error.API, Option.API and
// Reasoning.Producer.
const API = "converse"

// Stream event types, carried in the eventstream :event-type header.
const (
	EventMessageStart      = "messageStart"
	EventContentBlockStart = "contentBlockStart"
	EventContentBlockDelta = "contentBlockDelta"
	EventContentBlockStop  = "contentBlockStop"
	EventMessageStop       = "messageStop"
	EventMetadata          = "metadata"
)

// Stop reasons.
const (
	StopEndTurn               = "end_turn"
	StopToolUse               = "tool_use"
	StopMaxTokens             = "max_tokens"
	StopSequence              = "stop_sequence"
	StopGuardrailIntervened   = "guardrail_intervened"
	StopContentFiltered       = "content_filtered"
	StopContextWindowExceeded = "model_context_window_exceeded"
	StopMalformedModelOutput  = "malformed_model_output"
	StopMalformedToolUse      = "malformed_tool_use"
)

// Message roles, tool result statuses and the cache point type.
const (
	RoleUser      = "user"
	RoleAssistant = "assistant"

	ToolResultSuccess = "success"
	ToolResultError   = "error"

	CachePointDefault = "default"
)

// Request is the body of POST /model/{modelId}/converse(-stream). Its JSON
// encoding is hand-written (MarshalJSONTo); decoding uses the struct tags.
type Request struct {
	// ModelID goes in the path, not the body.
	ModelID         string           `json:"-"`
	Messages        []Message        `json:"messages"`
	System          []SystemBlock    `json:"system,omitzero"`
	InferenceConfig *InferenceConfig `json:"inferenceConfig,omitzero"`
	ToolConfig      *ToolConfig      `json:"toolConfig,omitzero"`
	// AdditionalModelRequestFields are passed to the model as-is: thinking
	// for Claude, reasoningConfig for Nova 2, top_k, ...
	AdditionalModelRequestFields map[string]jsontext.Value `json:"additionalModelRequestFields,omitzero"`
	OutputConfig                 *OutputConfig             `json:"outputConfig,omitzero"`
	// Extra holds members this package does not model (guardrailConfig,
	// performanceConfig, requestMetadata, serviceTier, and
	// additionalModelResponseFieldPaths, left out because fantasy events
	// have no slot for the fields it returns).
	// A key naming a modeled member replaces it; a nil or empty value
	// deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
}

// Message is one conversation turn; Role is "user" or "assistant".
type Message struct {
	Role    string         `json:"role"`
	Content []ContentBlock `json:"content"`
}

// ContentBlock is the content union: exactly one member is set. The zero
// block is an empty text block. Unmodeled members (video, citations,
// guardContent) are kept in Extra.
type ContentBlock struct {
	Text             string                 `json:"text,omitzero"`
	Image            *ImageBlock            `json:"image,omitzero"`
	Document         *DocumentBlock         `json:"document,omitzero"`
	ToolUse          *ToolUseBlock          `json:"toolUse,omitzero"`
	ToolResult       *ToolResultBlock       `json:"toolResult,omitzero"`
	ReasoningContent *ReasoningContentBlock `json:"reasoningContent,omitzero"`
	CachePoint       *CachePoint            `json:"cachePoint,omitzero"`
	// Extra: a key naming a modeled member replaces it; a nil or empty value deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
}

// isText reports whether b is a text block: no other member is set.
func (b *ContentBlock) isText() bool {
	return b.Image == nil && b.Document == nil && b.ToolUse == nil && b.ToolResult == nil &&
		b.ReasoningContent == nil && b.CachePoint == nil && len(b.Extra) == 0
}

// ImageBlock is an image; Format is png, jpeg, gif or webp.
type ImageBlock struct {
	Format string      `json:"format"`
	Source ImageSource `json:"source"`
}

// ImageSource holds the image inline (base64 on the wire) or in S3.
type ImageSource struct {
	Bytes      []byte      `json:"bytes,omitzero"`
	S3Location *S3Location `json:"s3Location,omitzero"`
}

// S3Location names an object in S3.
type S3Location struct {
	URI         string `json:"uri"`
	BucketOwner string `json:"bucketOwner,omitzero"`
}

// DocumentBlock is a document; Format is pdf, csv, doc, docx, xls, xlsx,
// html, txt or md. Name is required and restricted to alphanumerics,
// single spaces, hyphens, parentheses and square brackets.
type DocumentBlock struct {
	Format string         `json:"format,omitzero"`
	Name   string         `json:"name"`
	Source DocumentSource `json:"source"`
}

// DocumentSource holds the document inline, as text, or in S3.
type DocumentSource struct {
	Bytes      []byte      `json:"bytes,omitzero"`
	Text       string      `json:"text,omitzero"`
	S3Location *S3Location `json:"s3Location,omitzero"`
}

// ToolUseBlock is a tool call made by the model.
type ToolUseBlock struct {
	ToolUseID string         `json:"toolUseId"`
	Name      string         `json:"name"`
	Input     jsontext.Value `json:"input"`
	Type      string         `json:"type,omitzero"` // server_tool_use for server tools
}

// ToolResultBlock answers a ToolUseBlock. Status is success or error; AWS
// documents it for Nova and Claude only.
type ToolResultBlock struct {
	ToolUseID string              `json:"toolUseId"`
	Content   []ToolResultContent `json:"content"`
	Status    string              `json:"status,omitzero"`
	Type      string              `json:"type,omitzero"`
}

// ToolResultContent is the tool result union: text, json, image or document.
type ToolResultContent struct {
	Text     string         `json:"text,omitzero"`
	JSON     jsontext.Value `json:"json,omitzero"`
	Image    *ImageBlock    `json:"image,omitzero"`
	Document *DocumentBlock `json:"document,omitzero"`
	// Extra: a key naming a modeled member replaces it; a nil or empty value deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
}

// ReasoningContentBlock is model reasoning: signed text, or redacted bytes.
type ReasoningContentBlock struct {
	ReasoningText   *ReasoningText `json:"reasoningText,omitzero"`
	RedactedContent []byte         `json:"redactedContent,omitzero"`
}

// ReasoningText is reasoning in the clear; Signature verifies it on replay.
type ReasoningText struct {
	Text      string `json:"text"`
	Signature string `json:"signature,omitzero"`
}

// CachePoint marks the end of a cacheable prefix; Type is "default".
type CachePoint struct {
	Type string `json:"type"`
	TTL  string `json:"ttl,omitzero"` // 5m or 1h; empty is the default
}

// SystemBlock is the system prompt union: text, guardContent or cachePoint.
type SystemBlock struct {
	Text         string         `json:"text,omitzero"`
	GuardContent jsontext.Value `json:"guardContent,omitzero"`
	CachePoint   *CachePoint    `json:"cachePoint,omitzero"`
	// Extra: a key naming a modeled member replaces it; a nil or empty value deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
}

// InferenceConfig holds the portable sampling parameters.
type InferenceConfig struct {
	MaxTokens     int      `json:"maxTokens,omitzero"`
	Temperature   *float64 `json:"temperature,omitzero"`
	TopP          *float64 `json:"topP,omitzero"`
	StopSequences []string `json:"stopSequences,omitzero"`
}

// ToolConfig lists the tools and how the model may use them.
type ToolConfig struct {
	Tools      []Tool      `json:"tools"`
	ToolChoice *ToolChoice `json:"toolChoice,omitzero"`
}

// Tool is the tool union: a toolSpec or a cachePoint.
type Tool struct {
	ToolSpec   *ToolSpec   `json:"toolSpec,omitzero"`
	CachePoint *CachePoint `json:"cachePoint,omitzero"`
	// Extra holds members this struct does not model (systemTool, ...).
	// A key naming a modeled member replaces it; a nil or empty value
	// deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
}

// ToolSpec describes a client tool.
type ToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitzero"`
	InputSchema ToolInputSchema `json:"inputSchema"`
	// Extra holds members this struct does not model (strict, ...).
	// A key naming a modeled member replaces it; a nil or empty value
	// deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
}

// ToolInputSchema wraps the JSON Schema of a tool's input.
type ToolInputSchema struct {
	JSON jsontext.Value `json:"json"`
}

// ToolChoice is the union auto, any or tool. Converse has no "none".
// Auto and Any are members whose presence is the value, {}.
type ToolChoice struct {
	Auto *struct{}     `json:"auto,omitzero"`
	Any  *struct{}     `json:"any,omitzero"`
	Tool *SpecificTool `json:"tool,omitzero"`
}

// SpecificTool forces a call to the named tool.
type SpecificTool struct {
	Name string `json:"name"`
}

// OutputConfig constrains the response.
type OutputConfig struct {
	TextFormat *OutputFormat `json:"textFormat,omitzero"`
}

// OutputFormat is the structured output format; Type is json_schema.
type OutputFormat struct {
	Type      string          `json:"type"`
	Structure OutputStructure `json:"structure"`
}

// OutputStructure holds the schema.
type OutputStructure struct {
	JSONSchema JSONSchema `json:"jsonSchema"`
}

// JSONSchema is a schema sent as a JSON string, as the API requires.
type JSONSchema struct {
	Schema      string `json:"schema"`
	Name        string `json:"name,omitzero"`
	Description string `json:"description,omitzero"`
}

// Response is the body of a non-streaming reply.
type Response struct {
	Output     Output `json:"output"`
	StopReason string `json:"stopReason"`
	Usage      Usage  `json:"usage"`
	// Extra holds the rest: metrics, additionalModelResponseFields, trace,
	// performanceConfig, ...
	// A key naming a modeled member replaces it; a nil or empty value
	// deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
}

// Output wraps the reply message.
type Output struct {
	Message Message `json:"message"`
}

// Usage counts tokens. InputTokens excludes cache reads and writes
// (verified live: totalTokens = input + cacheRead + cacheWrite + output).
type Usage struct {
	InputTokens           int64 `json:"inputTokens"`
	OutputTokens          int64 `json:"outputTokens"`
	TotalTokens           int64 `json:"totalTokens"`
	CacheReadInputTokens  int64 `json:"cacheReadInputTokens,omitzero"`
	CacheWriteInputTokens int64 `json:"cacheWriteInputTokens,omitzero"`
}

// wireEvent is one eventstream message as the client's decoder reads it.
// Type comes from the :event-type header, not the payload. Fields are
// values so the decoder can reuse one wireEvent for every event.
type wireEvent struct {
	Type              string `json:"-"`
	ContentBlockIndex int    `json:"contentBlockIndex"`
	// messageStart
	Role string `json:"role,omitzero"`
	// contentBlockStart
	Start BlockStart `json:"start,omitzero"`
	// contentBlockDelta
	Delta BlockDelta `json:"delta,omitzero"`
	// messageStop
	StopReason string `json:"stopReason,omitzero"`
	// metadata; metrics and trace are skipped
	Usage Usage `json:"usage,omitzero"`
	// exceptions
	Message string `json:"message,omitzero"`
	// infoExtra holds bounded unmodeled top-level members (metrics, trace,
	// additionalModelResponseFields, ...) for ResponseInfo.Extra, only with
	// Request.CaptureExtra.
	infoExtra map[string]jsontext.Value
}

// BlockStart opens a tool use block; text and reasoning blocks have no
// start event and open with their first delta.
type BlockStart struct {
	ToolUse ToolUseStart `json:"toolUse,omitzero"`
}

// ToolUseStart names the tool call a block carries.
type ToolUseStart struct {
	ToolUseID string `json:"toolUseId"`
	Name      string `json:"name"`
	Type      string `json:"type,omitzero"`
}

// deltaKind says which member of a BlockDelta the decoder found.
type deltaKind uint8

const (
	deltaNone deltaKind = iota
	deltaText
	deltaToolUse
	deltaReasoning
)

// BlockDelta is the delta union.
type BlockDelta struct {
	// kind says which member was present, since each may legitimately be
	// empty; only this package's decoder sets it.
	kind             deltaKind
	Text             string         `json:"text,omitzero"`
	ToolUse          ToolUseDelta   `json:"toolUse,omitzero"`
	ReasoningContent ReasoningDelta `json:"reasoningContent,omitzero"`
}

// ToolUseDelta is a fragment of tool input JSON.
type ToolUseDelta struct {
	Input string `json:"input"`
}

// ReasoningDelta is a fragment of reasoning: text, signature or redacted
// bytes.
type ReasoningDelta struct {
	Text            string `json:"text,omitzero"`
	Signature       string `json:"signature,omitzero"`
	RedactedContent []byte `json:"redactedContent,omitzero"`
}
