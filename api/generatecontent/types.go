// Package generatecontent speaks Google's Gemini generateContent API
// (POST /models/{model}:streamGenerateContent?alt=sse).
//
// The wire types are exported: Request encodes and Response decodes, both
// hand-written. Client implements fantasy.Model on top of them; an Adapter
// retargets it at hosts that reuse the payloads (Vertex AI).
//
// A server speaks the API with DecodeRequest, WriteStream, WriteResponse and
// WriteError, not by marshaling the wire types the other way round, which
// only falls back to their struct tags.
//
// Thought signatures are opaque bytes the model attaches to any part. A
// signature on a thought part stays on its reasoning part; one on any other
// part (text, function call, file) becomes a reasoning part with no text
// placed immediately before it, and is put back on the part that follows it
// when the history is replayed, so every signature returns on the part it
// arrived on.
package generatecontent

import (
	"encoding/base64"
	"encoding/json/jsontext"
)

// API is the name this package uses in fantasy.Error.API, Option.API and
// Reasoning.Producer.
const API = "generatecontent"

// Roles of a Content.
const (
	RoleUser  = "user"
	RoleModel = "model"
)

// Finish reasons.
const (
	FinishStop                    = "STOP"
	FinishMaxTokens               = "MAX_TOKENS"
	FinishSafety                  = "SAFETY"
	FinishRecitation              = "RECITATION"
	FinishLanguage                = "LANGUAGE"
	FinishOther                   = "OTHER"
	FinishBlocklist               = "BLOCKLIST"
	FinishProhibitedContent       = "PROHIBITED_CONTENT"
	FinishSPII                    = "SPII"
	FinishMalformedFunctionCall   = "MALFORMED_FUNCTION_CALL"
	FinishImageSafety             = "IMAGE_SAFETY"
	FinishImageProhibitedContent  = "IMAGE_PROHIBITED_CONTENT"
	FinishImageRecitation         = "IMAGE_RECITATION"
	FinishUnexpectedToolCall      = "UNEXPECTED_TOOL_CALL"
	FinishTooManyToolCalls        = "TOO_MANY_TOOL_CALLS"
	FinishMissingThoughtSignature = "MISSING_THOUGHT_SIGNATURE"
)

// Function calling modes.
const (
	ModeAuto      = "AUTO"
	ModeAny       = "ANY"
	ModeNone      = "NONE"
	ModeValidated = "VALIDATED"
)

// SkipSignature is the documented placeholder thoughtSignature for function
// calls the model did not produce (history from another model); it turns
// off signature validation for that call. It is URL-safe base64, so as a
// Part.ThoughtSignature it is these bytes base64url-decoded, which the
// encoder writes back as exactly this string.
const SkipSignature = "skip_thought_signature_validator"

// skipStd is SkipSignature in the standard alphabet, as Encode first
// writes it.
const skipStd = "skip/thought/signature/validator"

// skipSignatureBytes returns SkipSignature decoded.
func skipSignatureBytes() []byte {
	b, _ := base64.URLEncoding.DecodeString(SkipSignature)
	return b
}

// Request is the body of generateContent. Its JSON encoding is
// hand-written (MarshalJSONTo); decoding uses the struct tags.
type Request struct {
	// Model goes in the path, not the body.
	Model             string            `json:"-"`
	Contents          []Content         `json:"contents"`
	SystemInstruction *Content          `json:"systemInstruction,omitzero"`
	Tools             []Tool            `json:"tools,omitzero"`
	ToolConfig        *ToolConfig       `json:"toolConfig,omitzero"`
	GenerationConfig  *GenerationConfig `json:"generationConfig,omitzero"`
	CachedContent     string            `json:"cachedContent,omitzero"`
	// Extra holds members this package does not model (safetySettings,
	// labels, serviceTier, ...).
	// A key naming a modeled member replaces it; a nil or empty value
	// deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
}

// Content is one turn; Role is "user" or "model" (empty for
// systemInstruction).
type Content struct {
	Role  string `json:"role,omitzero"`
	Parts []Part `json:"parts"`
}

// Part is the part union: one data member is set, plus optional thought
// and signature. A part with no data member is a text part, so an empty
// text part carrying only a signature encodes with "text":"".
type Part struct {
	Text             string            `json:"text,omitzero"`
	Thought          bool              `json:"thought,omitzero"`
	ThoughtSignature []byte            `json:"thoughtSignature,omitzero"`
	InlineData       *Blob             `json:"inlineData,omitzero"`
	FileData         *FileData         `json:"fileData,omitzero"`
	FunctionCall     *FunctionCall     `json:"functionCall,omitzero"`
	FunctionResponse *FunctionResponse `json:"functionResponse,omitzero"`
	// Extra holds unmodeled members (executableCode, codeExecutionResult,
	// videoMetadata, ...).
	// A key naming a modeled member replaces it; a nil or empty value
	// deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
	// Raw, when set, is written verbatim instead of the fields: a provider
	// part replayed as received.
	Raw jsontext.Value `json:"-"`
}

// isText reports whether p is a text part: no modeled data member, and
// either text or no unmodeled member (executableCode, ...) either.
func (p *Part) isText() bool {
	return p.InlineData == nil && p.FileData == nil && p.FunctionCall == nil &&
		p.FunctionResponse == nil && (len(p.Extra) == 0 || p.Text != "")
}

// Blob is inline media; Data is base64 on the wire.
type Blob struct {
	MimeType string `json:"mimeType"`
	Data     []byte `json:"data"`
}

// FileData references media by URI (Files API, gs://, https).
type FileData struct {
	MimeType string `json:"mimeType,omitzero"`
	FileURI  string `json:"fileUri"`
}

// FunctionCall is a tool call made by the model. ID is set by Gemini 3
// and later; older models leave it empty.
type FunctionCall struct {
	ID   string         `json:"id,omitzero"`
	Name string         `json:"name"`
	Args jsontext.Value `json:"args,omitzero"`
	// Extra: a key naming a modeled member replaces it; a nil or empty value deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
}

// FunctionResponse answers a FunctionCall. Response must be an object;
// by convention {"output": ...} or {"error": ...}. NewRequest leaves it
// empty for text results and the encoder writes {"output": text} (or
// "error") straight from the result, since building and re-validating
// multi-megabyte results dominated encoding; a Response set by an
// Adapter wins.
type FunctionResponse struct {
	ID       string         `json:"id,omitzero"`
	Name     string         `json:"name"`
	Response jsontext.Value `json:"response"`
	// Extra holds members this struct does not model (parts, willContinue, scheduling).
	// A key naming a modeled member replaces it; a nil or empty value
	// deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`

	text  string // result text when Response is empty
	isErr bool
}

// Tool holds function declarations, or a built-in tool in Extra
// ({"googleSearch":{}}, {"codeExecution":{}}, {"urlContext":{}}).
type Tool struct {
	FunctionDeclarations []FunctionDeclaration `json:"functionDeclarations,omitzero"`
	// Extra: a key naming a modeled member replaces it; a nil or empty value deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
}

// FunctionDeclaration describes a client tool. ParametersJSONSchema takes
// JSON Schema; Parameters is the older OpenAPI subset.
type FunctionDeclaration struct {
	Name                 string         `json:"name"`
	Description          string         `json:"description,omitzero"`
	ParametersJSONSchema jsontext.Value `json:"parametersJsonSchema,omitzero"`
	Parameters           jsontext.Value `json:"parameters,omitzero"`
	// Extra: a key naming a modeled member replaces it; a nil or empty value deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
}

// ToolConfig says how the model may use tools.
type ToolConfig struct {
	FunctionCallingConfig *FunctionCallingConfig `json:"functionCallingConfig,omitzero"`
	// Extra: a key naming a modeled member replaces it; a nil or empty value deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
}

// FunctionCallingConfig is the function calling mode and, for ANY, the
// functions the model may call.
type FunctionCallingConfig struct {
	Mode                 string   `json:"mode,omitzero"`
	AllowedFunctionNames []string `json:"allowedFunctionNames,omitzero"`
}

// GenerationConfig holds sampling, output format and thinking settings.
type GenerationConfig struct {
	MaxOutputTokens    int             `json:"maxOutputTokens,omitzero"`
	Temperature        *float64        `json:"temperature,omitzero"`
	TopP               *float64        `json:"topP,omitzero"`
	TopK               *int            `json:"topK,omitzero"`
	StopSequences      []string        `json:"stopSequences,omitzero"`
	ResponseMimeType   string          `json:"responseMimeType,omitzero"`
	ResponseJSONSchema jsontext.Value  `json:"responseJsonSchema,omitzero"`
	ThinkingConfig     *ThinkingConfig `json:"thinkingConfig,omitzero"`
	// Extra: a key naming a modeled member replaces it; a nil or empty value deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
}

// ThinkingConfig sets a token budget (Gemini 2.5) or a level (Gemini 3
// and later), and whether thought summaries are returned.
type ThinkingConfig struct {
	IncludeThoughts bool   `json:"includeThoughts,omitzero"`
	ThinkingBudget  *int   `json:"thinkingBudget,omitzero"`
	ThinkingLevel   string `json:"thinkingLevel,omitzero"` // MINIMAL | LOW | MEDIUM | HIGH
}

// Response is a reply, and each chunk of a streamed one. Fields are
// values so the stream decoder can reuse one Response per chunk.
type Response struct {
	Candidates     []Candidate    `json:"candidates,omitzero"`
	PromptFeedback PromptFeedback `json:"promptFeedback,omitzero"`
	UsageMetadata  UsageMetadata  `json:"usageMetadata,omitzero"`
	ModelVersion   string         `json:"modelVersion,omitzero"`
	ResponseID     string         `json:"responseId,omitzero"`
	// usageRaw is usageMetadata as the stream decoder leaves it: every
	// chunk repeats the running totals, so only the last is parsed.
	usageRaw []byte
	// Error is an in-stream failure; it is not part of a normal response.
	Error *Status `json:"error,omitzero"`
	// Extra: a key naming a modeled member replaces it; a nil or empty value deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
	// infoExtra holds bounded top-level response members for
	// ResponseInfo.Extra (promptFeedback, modelVersion and unmodeled
	// members), only with Request.CaptureExtra; it persists across a
	// stream's reused chunks.
	infoExtra map[string]jsontext.Value
}

// Candidate is one generated reply; the client reads only the first.
type Candidate struct {
	Content       Content `json:"content,omitzero"`
	FinishReason  string  `json:"finishReason,omitzero"`
	FinishMessage string  `json:"finishMessage,omitzero"`
	Index         int     `json:"index,omitzero"`
	// Extra holds members this struct does not model (safetyRatings, groundingMetadata, ...).
	// A key naming a modeled member replaces it; a nil or empty value
	// deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
}

// PromptFeedback reports a prompt blocked before generation.
type PromptFeedback struct {
	BlockReason        string `json:"blockReason,omitzero"`
	BlockReasonMessage string `json:"blockReasonMessage,omitzero"`
	// Extra: a key naming a modeled member replaces it; a nil or empty value deletes it, modeled members included; JSON null is sent as null.
	Extra map[string]jsontext.Value `json:",embed"`
}

// UsageMetadata counts tokens, cumulatively per chunk. PromptTokenCount
// includes CachedContentTokenCount; the documented total is prompt +
// toolUsePrompt + thoughts + candidates.
type UsageMetadata struct {
	PromptTokenCount        int64 `json:"promptTokenCount,omitzero"`
	CachedContentTokenCount int64 `json:"cachedContentTokenCount,omitzero"`
	CandidatesTokenCount    int64 `json:"candidatesTokenCount,omitzero"`
	ToolUsePromptTokenCount int64 `json:"toolUsePromptTokenCount,omitzero"`
	ThoughtsTokenCount      int64 `json:"thoughtsTokenCount,omitzero"`
	TotalTokenCount         int64 `json:"totalTokenCount,omitzero"`
}

// ErrorResponse is the body of a failed request.
type ErrorResponse struct {
	Error Status `json:"error"`
}

// Status is a google.rpc.Status: Status is the canonical code name
// (RESOURCE_EXHAUSTED); Details are typed detail objects.
type Status struct {
	Code    int              `json:"code"`
	Message string           `json:"message"`
	Status  string           `json:"status"`
	Details []jsontext.Value `json:"details,omitzero"`
}
