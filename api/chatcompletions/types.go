// Package chatcompletions speaks the OpenAI Chat Completions wire API
// (POST /chat/completions) and its many compatible servers.
//
// The exported structs mirror the wire format so they can be encoded as a
// client request today and decoded from one (or encoded as a response) by
// a server. Unknown members round-trip through each struct's Extra field.
package chatcompletions

import (
	"encoding/json/jsontext"

	"charm.land/fantasy/v2"
)

// API is the wire API name used in errors, options and reasoning Producer.
const API = "chatcompletions"

// Message roles.
const (
	RoleSystem    = "system"
	RoleDeveloper = "developer"
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
)

// Request is the body of POST /chat/completions.
type Request struct {
	Model               string          `json:"model"`
	Messages            []Message       `json:"messages"`
	Tools               []Tool          `json:"tools,omitzero"`
	ToolChoice          ToolChoice      `json:"tool_choice,omitzero"`
	ParallelToolCalls   *bool           `json:"parallel_tool_calls,omitzero"`
	MaxTokens           int             `json:"max_tokens,omitzero"`
	MaxCompletionTokens int             `json:"max_completion_tokens,omitzero"`
	Temperature         *float64        `json:"temperature,omitzero"`
	TopP                *float64        `json:"top_p,omitzero"`
	FrequencyPenalty    *float64        `json:"frequency_penalty,omitzero"`
	PresencePenalty     *float64        `json:"presence_penalty,omitzero"`
	Seed                *int64          `json:"seed,omitzero"`
	N                   int             `json:"n,omitzero"`
	Stop                Stop            `json:"stop,omitzero"`
	Stream              bool            `json:"stream,omitzero"`
	StreamOptions       *StreamOptions  `json:"stream_options,omitzero"`
	ReasoningEffort     string          `json:"reasoning_effort,omitzero"`
	ResponseFormat      *ResponseFormat `json:"response_format,omitzero"`
	User                string          `json:"user,omitzero"`
	// Extra holds members this struct does not model: a key naming a
	// modeled member replaces it; a nil or empty value deletes it (modeled
	// members included); JSON null is sent as null. Every Extra in this
	// package encodes the same way.
	Extra map[string]jsontext.Value `json:",embed"`
}

// StreamOptions configures a streamed response.
type StreamOptions struct {
	IncludeUsage bool `json:"include_usage,omitzero"`
	// Usage, ID, Created, Model, UsageExtra, UsageExtraFunc and UsageOnFinish
	// configure the server-side encoders (NewStreamEncoder and
	// EncodeResponseWith). They are ignored by the request encoder;
	// IncludeUsage remains the wire request setting.
	Usage bool   `json:"-"`
	ID    string `json:"-"`
	// Model is the model every chunk reports. When non-empty it replaces
	// the model of Start's info, so a gateway does not leak its upstream's
	// model name.
	Model string `json:"-"`
	// Created sets the unix-second timestamp emitted as "created"; 0 means
	// the current time. A stream stamps it once and reuses it on every chunk.
	Created int64 `json:"-"`
	// UsageOnFinish attaches the encoded usage object, UsageExtra included,
	// to the finish chunk itself instead of writing a separate trailing
	// choices:[] chunk. It applies when Usage is off; with Usage on, the
	// standard OpenAI trailing usage chunk is kept.
	UsageOnFinish bool `json:"-"`
	// UsageExtra holds extra members written into the emitted usage object,
	// such as Hyper's cost object and remaining hypercredits. A key replaces
	// the modeled member of the same name (cost included) rather than
	// duplicating it; a nil or empty value deletes it.
	UsageExtra map[string]jsontext.Value `json:"-"`
	// UsageExtraFunc computes the extra usage members from the final usage
	// at Finish, so usage-derived fields like cost and remaining are not
	// computed before the counts are known. When set, its result is used
	// instead of UsageExtra.
	UsageExtraFunc func(fantasy.Usage) map[string]jsontext.Value `json:"-"`
	// Extra: a key naming a modeled member replaces it; a nil or empty value deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
}

// Stop is one or more stop sequences; the wire accepts a string or an array.
type Stop []string

// Message is one chat message, in a request or a non-streamed response.
type Message struct {
	Role    string  `json:"role"`
	Content Content `json:"content,omitzero"`
	Name    string  `json:"name,omitzero"`
	// ReasoningContent is the thinking text that compatible servers
	// (DeepSeek, vLLM, llama.cpp, xAI, Z.ai) return and accept back.
	ReasoningContent string     `json:"reasoning_content,omitzero"`
	Refusal          string     `json:"refusal,omitzero"`
	ToolCalls        []ToolCall `json:"tool_calls,omitzero"`
	ToolCallID       string     `json:"tool_call_id,omitzero"`
	// Extra: a key naming a modeled member replaces it; a nil or empty value deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
}

// Content is a message's content: Text, or Parts when Parts is non-nil.
type Content struct {
	Text  string
	Parts []ContentPart
}

// TextContent returns string content.
func TextContent(s string) Content { return Content{Text: s} }

// IsZero reports whether c is absent, so omitzero drops it.
func (c Content) IsZero() bool { return c.Text == "" && c.Parts == nil }

// String joins the text of c.
func (c Content) String() string {
	if c.Parts == nil {
		return c.Text
	}
	var n int
	for _, p := range c.Parts {
		n += len(p.Text)
	}
	b := make([]byte, 0, n)
	for _, p := range c.Parts {
		if p.Type == PartText {
			b = append(b, p.Text...)
		}
	}
	return string(b)
}

// Content part types.
const (
	PartText       = "text"
	PartImageURL   = "image_url"
	PartInputAudio = "input_audio"
	PartFile       = "file"
	PartRefusal    = "refusal"
)

// ContentPart is one element of array content; Type says which field is set.
type ContentPart struct {
	Type       string      `json:"type"`
	Text       string      `json:"text,omitzero"`
	Refusal    string      `json:"refusal,omitzero"`
	ImageURL   *ImageURL   `json:"image_url,omitzero"`
	InputAudio *InputAudio `json:"input_audio,omitzero"`
	File       *FileData   `json:"file,omitzero"`
	// Extra: a key naming a modeled member replaces it; a nil or empty value deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
}

// ImageURL is an http(s) URL or a data: URI.
type ImageURL struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitzero"`
}

// InputAudio is base64 audio; Format is "wav" or "mp3".
type InputAudio struct {
	Data   string `json:"data"`
	Format string `json:"format"`
}

// FileData is an inline file (data: URI in FileData) or an uploaded FileID.
type FileData struct {
	FileData string `json:"file_data,omitzero"`
	FileID   string `json:"file_id,omitzero"`
	Filename string `json:"filename,omitzero"`
}

// ToolCall is a function call in an assistant message or a stream delta.
// Index is set only in stream deltas, and is nil when the server omits it.
type ToolCall struct {
	Index    *int         `json:"index,omitzero"`
	ID       string       `json:"id,omitzero"`
	Type     string       `json:"type,omitzero"`
	Function FunctionCall `json:"function"`
	// Extra: a key naming a modeled member replaces it; a nil or empty value deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
}

// FunctionCall names a function and carries its JSON arguments as a string.
type FunctionCall struct {
	Name      string `json:"name,omitzero"`
	Arguments string `json:"arguments"`
}

// Tool declares a function the model may call.
type Tool struct {
	Type     string   `json:"type"`
	Function Function `json:"function"`
	// Extra: a key naming a modeled member replaces it; a nil or empty value deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
}

// Function describes a callable function. Parameters is passed verbatim.
type Function struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitzero"`
	Parameters  jsontext.Value `json:"parameters,omitzero"`
	Strict      *bool          `json:"strict,omitzero"`
}

// Tool choice modes.
const (
	ToolChoiceAuto     = "auto"
	ToolChoiceNone     = "none"
	ToolChoiceRequired = "required"
)

// ToolChoice is "auto", "none", "required", or a named function. On the
// wire a named choice is {"type":"function","function":{"name":...}}.
type ToolChoice struct {
	Mode     string // auto, none or required; ignored when Function is set
	Function string // force this function
}

// IsZero reports whether no choice is set.
func (t ToolChoice) IsZero() bool { return t.Mode == "" && t.Function == "" }

// ResponseFormat constrains the output: "text", "json_object" or "json_schema".
type ResponseFormat struct {
	Type       string      `json:"type"`
	JSONSchema *JSONSchema `json:"json_schema,omitzero"`
}

// JSONSchema is a named output schema. Schema is passed verbatim.
type JSONSchema struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitzero"`
	Schema      jsontext.Value `json:"schema,omitzero"`
	Strict      *bool          `json:"strict,omitzero"`
}

// Chunk is one streamed "chat.completion.chunk" event.
type Chunk struct {
	ID                string   `json:"id"`
	Object            string   `json:"object,omitzero"`
	Created           int64    `json:"created,omitzero"`
	Model             string   `json:"model,omitzero"`
	SystemFingerprint string   `json:"system_fingerprint,omitzero"`
	Choices           []Choice `json:"choices"`
	// Usage is set on the final chunk when stream_options.include_usage is on.
	Usage *Usage `json:"usage,omitzero"`
	// Error is set when the server reports a failure mid-stream.
	Error *ErrorBody `json:"error,omitzero"`
	// Extra: a key naming a modeled member replaces it; a nil or empty value deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
}

// Choice is one streamed choice.
type Choice struct {
	Index        int    `json:"index"`
	Delta        Delta  `json:"delta"`
	FinishReason string `json:"finish_reason,omitzero"`
	// Extra: a key naming a modeled member replaces it; a nil or empty value deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
}

// Delta is the increment carried by a streamed choice. Reasoning text
// arrives in ReasoningContent, Reasoning or ReasoningText depending on the
// server.
type Delta struct {
	Role             string     `json:"role,omitzero"`
	Content          string     `json:"content,omitzero"`
	ReasoningContent string     `json:"reasoning_content,omitzero"`
	Reasoning        string     `json:"reasoning,omitzero"`
	ReasoningText    string     `json:"reasoning_text,omitzero"`
	Refusal          string     `json:"refusal,omitzero"`
	ToolCalls        []ToolCall `json:"tool_calls,omitzero"`
	// Extra: a key naming a modeled member replaces it; a nil or empty value deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
	// ReasoningParts are reasoning pieces an adapter's MemberFunc decoded
	// from vendor members (OpenRouter's reasoning_details). When set they
	// replace the reasoning text fields: each piece's Text extends the open
	// reasoning part with the same Producer, an ID names it, and a piece
	// with Signature or Encrypted completes it.
	ReasoningParts []fantasy.Reasoning `json:"-"`
}

// thinking returns the reasoning text, whichever field carried it.
func (d *Delta) thinking() string {
	switch {
	case d.ReasoningContent != "":
		return d.ReasoningContent
	case d.Reasoning != "":
		return d.Reasoning
	}
	return d.ReasoningText
}

// Response is a non-streamed "chat.completion".
type Response struct {
	ID                string           `json:"id"`
	Object            string           `json:"object,omitzero"`
	Created           int64            `json:"created,omitzero"`
	Model             string           `json:"model"`
	SystemFingerprint string           `json:"system_fingerprint,omitzero"`
	Choices           []ResponseChoice `json:"choices"`
	Usage             *Usage           `json:"usage,omitzero"`
	// Extra: a key naming a modeled member replaces it; a nil or empty value deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
}

// ResponseChoice is one non-streamed choice.
type ResponseChoice struct {
	Index        int     `json:"index"`
	Message      Message `json:"message"`
	FinishReason string  `json:"finish_reason,omitzero"`
	// Extra: a key naming a modeled member replaces it; a nil or empty value deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
}

// Usage counts tokens. PromptTokens includes cached tokens; whether
// CompletionTokens includes reasoning tokens varies by server.
type Usage struct {
	PromptTokens            int64                   `json:"prompt_tokens"`
	CompletionTokens        int64                   `json:"completion_tokens"`
	TotalTokens             int64                   `json:"total_tokens"`
	PromptTokensDetails     PromptTokensDetails     `json:"prompt_tokens_details,omitzero"`
	CompletionTokensDetails CompletionTokensDetails `json:"completion_tokens_details,omitzero"`
	// Cost is the charge in USD, reported by OpenRouter and Vercel as a
	// number and by Hyper as an object {"usd": ..., "hypercredits": ...},
	// whose usd member the decoder reads. It encodes as a number.
	Cost float64 `json:"cost,omitzero"`
	// Extra: a key naming a modeled member replaces it; a nil or empty value deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
}

// PromptTokensDetails breaks down PromptTokens.
type PromptTokensDetails struct {
	CachedTokens int64 `json:"cached_tokens,omitzero"`
	// CacheWriteTokens is reported by OpenRouter and some proxies.
	CacheWriteTokens int64 `json:"cache_write_tokens,omitzero"`
	AudioTokens      int64 `json:"audio_tokens,omitzero"`
}

// CompletionTokensDetails breaks down CompletionTokens.
type CompletionTokensDetails struct {
	ReasoningTokens          int64 `json:"reasoning_tokens,omitzero"`
	AudioTokens              int64 `json:"audio_tokens,omitzero"`
	AcceptedPredictionTokens int64 `json:"accepted_prediction_tokens,omitzero"`
	RejectedPredictionTokens int64 `json:"rejected_prediction_tokens,omitzero"`
}

// ErrorResponse is the body of a failed request.
type ErrorResponse struct {
	Error ErrorBody `json:"error"`
}

// ErrorBody describes a failure. Some servers send a bare string instead of
// an object, or a number for Code; decoding accepts both.
type ErrorBody struct {
	Message string `json:"message"`
	Type    string `json:"type,omitzero"`
	Code    string `json:"code,omitzero"`
	Param   string `json:"param,omitzero"`
}
