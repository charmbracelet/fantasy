// Package messages speaks the Anthropic Messages API (POST /v1/messages).
//
// The wire types are exported. The client's direction is hand-written and
// tested: Request encodes, Response and StreamEvent decode. The server's
// direction is too: DecodeRequest reads a Request into a fantasy.Request,
// and EncodeResponse, NewStreamEncoder and EncodeError write a reply, a
// stream and an error back (server_*.go). Client implements fantasy.Model
// on top of them; an Adapter retargets it at hosts that reuse the payloads
// (Bedrock, Vertex).
package messages

import (
	"encoding/json/jsontext"
)

// API is the name this package uses in fantasy.Error.API, Option.API and
// Reasoning.Producer.
const API = "messages"

// Content block types.
const (
	BlockText             = "text"
	BlockImage            = "image"
	BlockDocument         = "document"
	BlockThinking         = "thinking"
	BlockRedactedThinking = "redacted_thinking"
	BlockToolUse          = "tool_use"
	BlockToolResult       = "tool_result"
)

// Stream event types.
const (
	EventMessageStart      = "message_start"
	EventContentBlockStart = "content_block_start"
	EventContentBlockDelta = "content_block_delta"
	EventContentBlockStop  = "content_block_stop"
	EventMessageDelta      = "message_delta"
	EventMessageStop       = "message_stop"
	EventPing              = "ping"
	EventError             = "error"
)

// Delta types inside content_block_delta.
const (
	DeltaText      = "text_delta"
	DeltaThinking  = "thinking_delta"
	DeltaSignature = "signature_delta"
	DeltaInputJSON = "input_json_delta"
	// DeltaCitations adds delta.citation to the citations of a text block.
	DeltaCitations = "citations_delta"
	// DeltaCompaction adds delta.content to the content of a compaction
	// block, which this package keeps as a provider part, and sets its
	// encrypted_content.
	DeltaCompaction = "compaction_delta"
)

// Request is the body of POST /v1/messages. Its JSON encoding is
// hand-written (MarshalJSONTo); decoding uses the struct tags.
type Request struct {
	// Model is omitted when empty, for hosts that put it in the path.
	Model         string        `json:"model,omitzero"`
	MaxTokens     int           `json:"max_tokens"`
	System        Content       `json:"system,omitzero"`
	Messages      []Message     `json:"messages"`
	Tools         []Tool        `json:"tools,omitzero"`
	ToolChoice    *ToolChoice   `json:"tool_choice,omitzero"`
	Temperature   *float64      `json:"temperature,omitzero"`
	TopP          *float64      `json:"top_p,omitzero"`
	TopK          *int          `json:"top_k,omitzero"`
	StopSequences []string      `json:"stop_sequences,omitzero"`
	Stream        bool          `json:"stream,omitzero"`
	Thinking      *Thinking     `json:"thinking,omitzero"`
	OutputConfig  *OutputConfig `json:"output_config,omitzero"`
	Metadata      *Metadata     `json:"metadata,omitzero"`
	// Extra holds members this package does not model.
	// A key naming a modeled member replaces it; a nil or empty value
	// deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
}

// Message is one conversation turn; Role is "user" or "assistant".
type Message struct {
	Role    string  `json:"role"`
	Content Content `json:"content"`
}

// Content is a list of blocks. It decodes from a bare string too, which
// the API accepts for system prompts, messages and tool results.
type Content []ContentBlock

// ContentBlock is the union of content blocks; Type selects which fields
// apply. Blocks of a type this package does not model keep their JSON in
// Raw and are written back verbatim.
type ContentBlock struct {
	Type string `json:"type"`

	// text
	Text string `json:"text,omitzero"`

	// image, document
	Source  *Source `json:"source,omitzero"`
	Title   string  `json:"title,omitzero"`
	Context string  `json:"context,omitzero"`

	// thinking
	Thinking  string `json:"thinking,omitzero"`
	Signature string `json:"signature,omitzero"`

	// redacted_thinking
	Data string `json:"data,omitzero"`

	// tool_use
	ID    string         `json:"id,omitzero"`
	Name  string         `json:"name,omitzero"`
	Input jsontext.Value `json:"input,omitzero"`

	// tool_result
	ToolUseID string  `json:"tool_use_id,omitzero"`
	Content   Content `json:"content,omitzero"`
	IsError   bool    `json:"is_error,omitzero"`

	CacheControl *CacheControl `json:"cache_control,omitzero"`

	// Extra holds unmodeled members of a modeled block (citations, caller):
	// A key naming a modeled member replaces it; a nil or empty value
	// deletes it, modeled members included; JSON null is sent as null.
	// The citations of a text block are kept here, as the API sent the
	// array, in whole replies and in content_block_start alike.
	Extra map[string]jsontext.Value `json:",embed"`
	// Raw is the whole block when Type is not modeled (server_tool_use,
	// web_search_tool_result, computer use, ...), replayed byte for byte.
	Raw jsontext.Value `json:"-"`
}

// Source is where an image or document comes from.
type Source struct {
	Type      string `json:"type"` // base64 | url | text
	MediaType string `json:"media_type,omitzero"`
	// Data is base64 for type base64 and plain text for type text.
	Data string `json:"data,omitzero"`
	URL  string `json:"url,omitzero"`
	// Extra: a key naming a modeled member replaces it; a nil or empty value deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
}

// CacheControl marks a prompt cache breakpoint.
type CacheControl struct {
	Type string `json:"type"`         // ephemeral
	TTL  string `json:"ttl,omitzero"` // "5m" or "1h"; empty is the API default
}

// Tool describes a client tool, or a server tool when Type is set.
type Tool struct {
	Type        string `json:"type,omitzero"`
	Name        string `json:"name"`
	Description string `json:"description,omitzero"`
	// InputSchema is sent verbatim.
	InputSchema  jsontext.Value `json:"input_schema,omitzero"`
	CacheControl *CacheControl  `json:"cache_control,omitzero"`
	// Extra: a key naming a modeled member replaces it; a nil or empty value deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
}

// ToolChoice says how the model may use tools.
type ToolChoice struct {
	Type                   string `json:"type"` // auto | any | tool | none
	Name                   string `json:"name,omitzero"`
	DisableParallelToolUse bool   `json:"disable_parallel_tool_use,omitzero"`
}

// Thinking configures extended thinking.
type Thinking struct {
	Type         string `json:"type"` // enabled | adaptive | disabled
	BudgetTokens int    `json:"budget_tokens,omitzero"`
	Display      string `json:"display,omitzero"` // summarized | omitted
}

// OutputConfig holds output effort and structured output format.
type OutputConfig struct {
	Effort string        `json:"effort,omitzero"` // low | medium | high | xhigh | max
	Format *OutputFormat `json:"format,omitzero"`
}

// OutputFormat constrains the response to a JSON schema.
type OutputFormat struct {
	Type   string         `json:"type"` // json_schema
	Schema jsontext.Value `json:"schema"`
}

// Metadata is request metadata.
type Metadata struct {
	UserID string `json:"user_id,omitzero"`
}

// Response is a non-streaming reply, and the message in message_start.
type Response struct {
	ID           string  `json:"id"`
	Type         string  `json:"type"`
	Role         string  `json:"role"`
	Model        string  `json:"model"`
	Content      Content `json:"content"`
	StopReason   string  `json:"stop_reason,omitzero"`
	StopSequence string  `json:"stop_sequence,omitzero"`
	Usage        Usage   `json:"usage"`
	// Extra: a key naming a modeled member replaces it; a nil or empty value deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
	// infoExtra holds bounded top-level message members for
	// ResponseInfo.Extra; filled only when Request.CaptureExtra is set, on
	// stream and whole-reply decodes.
	infoExtra map[string]jsontext.Value
}

// Usage counts tokens. InputTokens excludes cache reads and writes.
type Usage struct {
	InputTokens              int64 `json:"input_tokens,omitzero"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens,omitzero"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens,omitzero"`
	OutputTokens             int64 `json:"output_tokens"`
	// Extra: a key naming a modeled member replaces it; a nil or empty value deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
	// infoExtra holds bounded unmodeled usage members (service_tier,
	// inference_geo, ...) for ResponseInfo.Extra, only with Request.CaptureExtra.
	infoExtra map[string]jsontext.Value
}

// StreamEvent is one SSE payload. Fields are values, not pointers, so the
// stream decoder can reuse one StreamEvent for every event.
type StreamEvent struct {
	Type string `json:"type"`
	// Index is the block index for content_block_* events; it is always
	// written because 0 is a valid index.
	Index        int          `json:"index"`
	Message      Response     `json:"message,omitzero"`       // message_start
	ContentBlock ContentBlock `json:"content_block,omitzero"` // content_block_start
	Delta        Delta        `json:"delta,omitzero"`         // content_block_delta, message_delta
	Usage        Usage        `json:"usage,omitzero"`         // message_delta
	Error        ErrorDetail  `json:"error,omitzero"`         // error
	failed       bool         // an error member that is not null was read
}

// Delta is the union of content_block_delta and message_delta deltas.
type Delta struct {
	Type         string `json:"type,omitzero"`
	Text         string `json:"text,omitzero"`
	Thinking     string `json:"thinking,omitzero"`
	Signature    string `json:"signature,omitzero"`
	PartialJSON  string `json:"partial_json,omitzero"`
	StopReason   string `json:"stop_reason,omitzero"`
	StopSequence string `json:"stop_sequence,omitzero"`
	// Content is the summary a compaction_delta adds to its block.
	Content string `json:"content,omitzero"`
	// EncryptedContent is the opaque form of that summary, which goes back
	// to the server with the block.
	EncryptedContent string `json:"encrypted_content,omitzero"`

	// Citation is the citation a citations_delta adds to its block, as
	// the API sent the object.
	Citation jsontext.Value `json:"citation,omitzero"`
	// infoExtra holds bounded unmodeled delta members (stop_details,
	// container, ...) for ResponseInfo.Extra, only with Request.CaptureExtra.
	infoExtra map[string]jsontext.Value
}

// ErrorResponse is the body of a failed request.
type ErrorResponse struct {
	Type      string      `json:"type"` // error
	Error     ErrorDetail `json:"error"`
	RequestID string      `json:"request_id,omitzero"`
}

// ErrorDetail names an error, e.g. overloaded_error.
type ErrorDetail struct {
	Type    string `json:"type"`
	Message string `json:"message"`
	// code is the raw code of a gateway's error, which has no type; a
	// number is read as an HTTP status.
	code string
}
