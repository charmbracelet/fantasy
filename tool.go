package fantasy

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"

	"charm.land/fantasy/schema"
)

// Schema represents a JSON schema for tool input validation.
type Schema = schema.Schema

// ToolInfo represents tool metadata, matching the existing pattern.
type ToolInfo struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
	Required    []string       `json:"required"`
	Parallel    bool           `json:"parallel"` // Whether this tool can run in parallel with other tools
}

// ToolCall represents a tool invocation, matching the existing pattern.
type ToolCall struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Input string `json:"input"`
}

// ToolResponse represents the response from a tool execution, matching the existing pattern.
//
// A failure, whether a returned error or IsError, reaches the model as an
// error result and does not end the run. Returning an error discards the
// response, so a tool with a message for the model returns
// NewTextErrorResponse with a nil error.
type ToolResponse struct {
	Type    string `json:"type"`
	Content string `json:"content"`
	// Data contains binary data for image/media responses (e.g., image bytes, audio data).
	Data []byte `json:"data,omitempty"`
	// MediaType specifies the MIME type of the media (e.g., "image/png", "audio/wav").
	MediaType string `json:"media_type,omitempty"`
	Metadata  string `json:"metadata,omitempty"`
	// IsError marks the response as a failure and is non fatal
	IsError bool `json:"is_error"`
	// StopTurn ends the agent loop after this toolcall and is fatal
	StopTurn bool `json:"stop_turn,omitempty"`
}

// NewTextResponse creates a text response.
func NewTextResponse(content string) ToolResponse {
	return ToolResponse{
		Type:    "text",
		Content: content,
	}
}

// NewTextErrorResponse creates an error response. The model sees the content
// and gets to try again.
func NewTextErrorResponse(content string) ToolResponse {
	return ToolResponse{
		Type:    "text",
		Content: content,
		IsError: true,
	}
}

// NewImageResponse creates an image response with binary data.
func NewImageResponse(data []byte, mediaType string) ToolResponse {
	return ToolResponse{
		Type:      "image",
		Data:      data,
		MediaType: mediaType,
	}
}

// NewMediaResponse creates a media response with binary data (e.g., audio, video).
func NewMediaResponse(data []byte, mediaType string) ToolResponse {
	return ToolResponse{
		Type:      "media",
		Data:      data,
		MediaType: mediaType,
	}
}

// WithResponseMetadata adds metadata to a response.
func WithResponseMetadata(response ToolResponse, metadata any) ToolResponse {
	if metadata != nil {
		metadataBytes, err := json.Marshal(metadata)
		if err != nil {
			return response
		}
		response.Metadata = string(metadataBytes)
	}
	return response
}

// AgentTool represents a tool that can be called by a language model.
// This matches the existing BaseTool interface pattern.
type AgentTool interface {
	Info() ToolInfo
	Run(ctx context.Context, params ToolCall) (ToolResponse, error)
	ProviderOptions() ProviderOptions
	SetProviderOptions(opts ProviderOptions)
}

// NewAgentTool creates a typed tool from a function with automatic schema generation.
// This is the recommended way to create tools.
func NewAgentTool[TInput any](
	name string,
	description string,
	fn func(ctx context.Context, input TInput, call ToolCall) (ToolResponse, error),
) AgentTool {
	var input TInput
	schema := schema.Generate(reflect.TypeOf(input))

	return &funcToolWrapper[TInput]{
		name:        name,
		description: description,
		fn:          fn,
		schema:      schema,
		parallel:    false, // Default to sequential execution
	}
}

// NewParallelAgentTool creates a typed tool from a function with automatic schema generation.
// This also marks a tool as safe to run in parallel with other tools.
func NewParallelAgentTool[TInput any](
	name string,
	description string,
	fn func(ctx context.Context, input TInput, call ToolCall) (ToolResponse, error),
) AgentTool {
	tool := NewAgentTool(name, description, fn)
	// Try to use the SetParallel method if available
	if setter, ok := tool.(interface{ SetParallel(bool) }); ok {
		setter.SetParallel(true)
	}
	return tool
}

// funcToolWrapper wraps a function to implement the AgentTool interface.
type funcToolWrapper[TInput any] struct {
	name            string
	description     string
	fn              func(ctx context.Context, input TInput, call ToolCall) (ToolResponse, error)
	schema          Schema
	providerOptions ProviderOptions
	parallel        bool
}

func (w *funcToolWrapper[TInput]) SetProviderOptions(opts ProviderOptions) {
	w.providerOptions = opts
}

func (w *funcToolWrapper[TInput]) ProviderOptions() ProviderOptions {
	return w.providerOptions
}

func (w *funcToolWrapper[TInput]) SetParallel(parallel bool) {
	w.parallel = parallel
}

func (w *funcToolWrapper[TInput]) Info() ToolInfo {
	if w.schema.Required == nil {
		w.schema.Required = []string{}
	}
	return ToolInfo{
		Name:        w.name,
		Description: w.description,
		Parameters:  schema.ToParameters(w.schema),
		Required:    w.schema.Required,
		Parallel:    w.parallel,
	}
}

func (w *funcToolWrapper[TInput]) Run(ctx context.Context, params ToolCall) (ToolResponse, error) {
	var input TInput
	if err := json.Unmarshal([]byte(params.Input), &input); err != nil {
		return NewTextErrorResponse(fmt.Sprintf("invalid parameters: %s", err)), nil
	}

	return w.fn(ctx, input, params)
}

// InputSchemaProvider is implemented by tools that carry a complete JSON
// Schema for their input, such as an MCP server's inputSchema. InputSchema
// returns the final wire schema, already normalized: the agent sends it
// verbatim and never mutates it. It takes precedence over ToolInfo's
// Parameters and Required. NewSchemaAgentTool implements it for a raw
// schema; custom AgentTool implementations may implement it directly.
type InputSchemaProvider interface {
	InputSchema() map[string]any
}

// NewSchemaAgentTool creates a tool from a complete JSON Schema and a
// plain handler, for tools whose schema arrives from outside reflection —
// an MCP server's inputSchema is the usual source.
//
// The schema is deep-cloned and normalized once, at construction: the
// caller's map is never mutated, large schemas are not re-processed on
// every agent step, and root-level keys such as $defs are preserved so
// $ref values stay resolvable. Required parameter names are read from the
// schema's own "required" key for tool-call validation.
func NewSchemaAgentTool(
	name string,
	description string,
	inputSchema map[string]any,
	fn func(ctx context.Context, call ToolCall) (ToolResponse, error),
) AgentTool {
	if inputSchema == nil {
		inputSchema = map[string]any{}
	}
	normalized := cloneJSONSchema(inputSchema)
	if normalized["type"] == nil {
		normalized["type"] = "object"
	}
	schema.Normalize(normalized)
	return &schemaToolWrapper{
		name:        name,
		description: description,
		inputSchema: normalized,
		required:    requiredFromSchema(normalized),
		fn:          fn,
	}
}

// schemaToolWrapper implements AgentTool around a caller-supplied,
// already-normalized input schema.
type schemaToolWrapper struct {
	name            string
	description     string
	inputSchema     map[string]any
	required        []string
	fn              func(ctx context.Context, call ToolCall) (ToolResponse, error)
	providerOptions ProviderOptions
	parallel        bool
}

func (w *schemaToolWrapper) SetProviderOptions(opts ProviderOptions) {
	w.providerOptions = opts
}

func (w *schemaToolWrapper) ProviderOptions() ProviderOptions {
	return w.providerOptions
}

func (w *schemaToolWrapper) SetParallel(parallel bool) {
	w.parallel = parallel
}

func (w *schemaToolWrapper) Info() ToolInfo {
	return ToolInfo{
		Name:        w.name,
		Description: w.description,
		Required:    w.required,
		Parallel:    w.parallel,
	}
}

func (w *schemaToolWrapper) InputSchema() map[string]any {
	return w.inputSchema
}

func (w *schemaToolWrapper) Run(ctx context.Context, call ToolCall) (ToolResponse, error) {
	return w.fn(ctx, call)
}

// requiredFromSchema reads the schema's top-level "required" key,
// tolerating both []string and JSON-decoded []any elements.
func requiredFromSchema(schema map[string]any) []string {
	switch required := schema["required"].(type) {
	case []string:
		return required
	case []any:
		names := make([]string, 0, len(required))
		for _, v := range required {
			if s, ok := v.(string); ok {
				names = append(names, s)
			}
		}
		return names
	default:
		return nil
	}
}

// cloneJSONSchema returns a deep copy of node so normalization can mutate
// the copy without touching the caller's document. JSON-decoded maps and
// slices, as well as typed string slices supported by requiredFromSchema, are
// cloned recursively. Scalar values are immutable and shared.
func cloneJSONSchema(node map[string]any) map[string]any {
	cloned := maps.Clone(node)
	for key, value := range cloned {
		cloned[key] = cloneJSONValue(value)
	}
	return cloned
}

func cloneJSONValue(value any) any {
	switch v := value.(type) {
	case map[string]any:
		return cloneJSONSchema(v)
	case []string:
		return slices.Clone(v)
	case []any:
		items := make([]any, len(v))
		for i, item := range v {
			items[i] = cloneJSONValue(item)
		}
		return items
	default:
		return value
	}
}
