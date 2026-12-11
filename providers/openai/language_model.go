package openai

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"charm.land/fantasy"
	"charm.land/fantasy/object"
	"charm.land/fantasy/schema"
	"github.com/charmbracelet/openai-go"
	"github.com/charmbracelet/openai-go/option"
	"github.com/charmbracelet/openai-go/packages/param"
	"github.com/charmbracelet/openai-go/shared"
	"github.com/google/uuid"
)

type languageModel struct {
	provider                   string
	modelID                    string
	client                     openai.Client
	objectMode                 fantasy.ObjectMode
	prepareCallFunc            LanguageModelPrepareCallFunc
	mapFinishReasonFunc        LanguageModelMapFinishReasonFunc
	extraContentFunc           LanguageModelExtraContentFunc
	usageFunc                  LanguageModelUsageFunc
	streamUsageFunc            LanguageModelStreamUsageFunc
	streamExtraFunc            LanguageModelStreamExtraFunc
	streamProviderMetadataFunc LanguageModelStreamProviderMetadataFunc
	headerFunc                 LanguageModelHeaderFunc
	toPromptFunc               LanguageModelToPromptFunc
}

// LanguageModelOption is a function that configures a languageModel.
type LanguageModelOption = func(*languageModel)

// WithLanguageModelPrepareCallFunc sets the prepare call function for the language model.
func WithLanguageModelPrepareCallFunc(fn LanguageModelPrepareCallFunc) LanguageModelOption {
	return func(l *languageModel) {
		l.prepareCallFunc = fn
	}
}

// WithLanguageModelMapFinishReasonFunc sets the map finish reason function for the language model.
func WithLanguageModelMapFinishReasonFunc(fn LanguageModelMapFinishReasonFunc) LanguageModelOption {
	return func(l *languageModel) {
		l.mapFinishReasonFunc = fn
	}
}

// WithLanguageModelExtraContentFunc sets the extra content function for the language model.
func WithLanguageModelExtraContentFunc(fn LanguageModelExtraContentFunc) LanguageModelOption {
	return func(l *languageModel) {
		l.extraContentFunc = fn
	}
}

// WithLanguageModelStreamExtraFunc sets the stream extra function for the language model.
func WithLanguageModelStreamExtraFunc(fn LanguageModelStreamExtraFunc) LanguageModelOption {
	return func(l *languageModel) {
		l.streamExtraFunc = fn
	}
}

// WithLanguageModelUsageFunc sets the usage function for the language model.
func WithLanguageModelUsageFunc(fn LanguageModelUsageFunc) LanguageModelOption {
	return func(l *languageModel) {
		l.usageFunc = fn
	}
}

// WithLanguageModelStreamUsageFunc sets the stream usage function for the language model.
func WithLanguageModelStreamUsageFunc(fn LanguageModelStreamUsageFunc) LanguageModelOption {
	return func(l *languageModel) {
		l.streamUsageFunc = fn
	}
}

// WithLanguageModelHeaderFunc sets the response header function for the
// language model. When set, the HTTP response headers of each call are
// captured and passed to the function alongside the provider metadata,
// which it may mutate (e.g. copying headers of interest into ExtraFields).
// When unset, response headers are not captured at all.
func WithLanguageModelHeaderFunc(fn LanguageModelHeaderFunc) LanguageModelOption {
	return func(l *languageModel) {
		l.headerFunc = fn
	}
}

// WithLanguageModelToPromptFunc sets the to prompt function for the language model.
func WithLanguageModelToPromptFunc(fn LanguageModelToPromptFunc) LanguageModelOption {
	return func(l *languageModel) {
		l.toPromptFunc = fn
	}
}

// WithLanguageModelObjectMode sets the object generation mode.
func WithLanguageModelObjectMode(om fantasy.ObjectMode) LanguageModelOption {
	return func(l *languageModel) {
		// not supported
		if om == fantasy.ObjectModeJSON {
			om = fantasy.ObjectModeAuto
		}
		l.objectMode = om
	}
}

func newLanguageModel(modelID string, provider string, client openai.Client, opts ...LanguageModelOption) languageModel {
	model := languageModel{
		modelID:                    modelID,
		provider:                   provider,
		client:                     client,
		objectMode:                 fantasy.ObjectModeAuto,
		prepareCallFunc:            DefaultPrepareCallFunc,
		mapFinishReasonFunc:        DefaultMapFinishReasonFunc,
		usageFunc:                  DefaultUsageFunc,
		streamUsageFunc:            DefaultStreamUsageFunc,
		streamProviderMetadataFunc: DefaultStreamProviderMetadataFunc,
		toPromptFunc:               DefaultToPrompt,
	}

	for _, o := range opts {
		o(&model)
	}
	return model
}

type streamToolCall struct {
	id          string
	name        string
	arguments   string
	hasFinished bool
}

// firstUnindexedToolCallKey starts index-less call keys at math.MinInt64,
// far below any wire index providers send so they sort before indexed calls
// in arrival order.
const firstUnindexedToolCallKey int64 = math.MinInt64

// responseCapture holds the raw HTTP response of a call so response headers
// can be surfaced through provider metadata. Capturing is only enabled when
// a header func is configured on the language model.
type responseCapture struct {
	response *http.Response
}

// requestOptions returns the given per-call request options with the raw
// HTTP response capture appended when the given header func is configured.
func (c *responseCapture) requestOptions(headerFunc LanguageModelHeaderFunc, opts []option.RequestOption) []option.RequestOption {
	if headerFunc == nil {
		return opts
	}
	return append(opts,
		option.WithResponseInto(&c.response),
		option.WithMiddleware(drainOnCloseMiddleware),
	)
}

// drainOnCloseMiddleware wraps the response body so that a close before
// EOF — which the SSE stream does at its [DONE] sentinel — drains the
// remaining bytes first. net/http parses HTTP trailers only once the body
// has been read that far, so without the drain a trailer arriving after
// the stream's terminal event would be discarded.
func drainOnCloseMiddleware(req *http.Request, next option.MiddlewareNext) (*http.Response, error) {
	res, err := next(req)
	if err != nil || res == nil || res.Body == nil {
		return res, err
	}
	res.Body = &drainOnCloseBody{ReadCloser: res.Body}
	return res, err
}

// drainOnCloseBody reads the wrapped body to EOF before closing it.
type drainOnCloseBody struct {
	io.ReadCloser
}

func (b *drainOnCloseBody) Close() error {
	_, _ = io.Copy(io.Discard, b.ReadCloser)
	return b.ReadCloser.Close()
}

// header returns the captured response headers, with any HTTP trailers
// merged in (trailer keys win on collision), or nil when no response was
// captured. The header func runs after the response body has been fully
// consumed, so trailers — which net/http populates only then — are visible.
func (c *responseCapture) header() http.Header {
	if c.response == nil {
		return nil
	}
	if len(c.response.Trailer) == 0 {
		return c.response.Header
	}
	merged := c.response.Header.Clone()
	maps.Copy(merged, c.response.Trailer)
	return merged
}

// languageModelHeaderFunc returns the header func configured through the
// given language model options, if any. It is the only language model
// option also honored by the responses language model.
func languageModelHeaderFunc(opts []LanguageModelOption) LanguageModelHeaderFunc {
	var lm languageModel
	for _, opt := range opts {
		opt(&lm)
	}
	return lm.headerFunc
}

// applyHeaders invokes the configured header func against the non-stream
// provider metadata. It is a no-op when no header func is configured or no
// response was captured.
func (o languageModel) applyHeaders(header http.Header, providerMetadata fantasy.ProviderOptionsData) fantasy.ProviderOptionsData {
	if o.headerFunc == nil || header == nil {
		return providerMetadata
	}
	metadata, ok := providerMetadata.(*ProviderMetadata)
	if !ok {
		metadata = &ProviderMetadata{}
		providerMetadata = metadata
	}
	o.headerFunc(header, metadata)
	return providerMetadata
}

// applyHeadersStream invokes the configured header func against the stream
// provider metadata, creating the metadata when the stream carried none.
// It is a no-op when no header func is configured or no response was
// captured. It must run once, after the stream loop, because
// streamUsageFunc replaces the metadata on every chunk.
func (o languageModel) applyHeadersStream(header http.Header, providerMetadata *fantasy.ProviderMetadata) {
	if o.headerFunc == nil || header == nil {
		return
	}
	if *providerMetadata == nil {
		*providerMetadata = fantasy.ProviderMetadata{}
	}
	metadata, ok := (*providerMetadata)[Name].(*ProviderMetadata)
	if !ok {
		metadata = &ProviderMetadata{}
		(*providerMetadata)[Name] = metadata
	}
	o.headerFunc(header, metadata)
}

// Model implements fantasy.LanguageModel.
func (o languageModel) Model() string {
	return o.modelID
}

// Provider implements fantasy.LanguageModel.
func (o languageModel) Provider() string {
	return o.provider
}

func (o languageModel) prepareParams(call fantasy.Call) (*openai.ChatCompletionNewParams, []fantasy.CallWarning, error) {
	params := &openai.ChatCompletionNewParams{}
	messages, warnings := o.toPromptFunc(call.Prompt, o.provider, o.modelID)
	if call.TopK != nil {
		warnings = append(warnings, fantasy.CallWarning{
			Type:    fantasy.CallWarningTypeUnsupportedSetting,
			Setting: "top_k",
		})
	}

	if call.MaxOutputTokens != nil {
		params.MaxTokens = param.NewOpt(*call.MaxOutputTokens)
	}
	if call.Temperature != nil {
		params.Temperature = param.NewOpt(*call.Temperature)
	}
	if call.TopP != nil {
		params.TopP = param.NewOpt(*call.TopP)
	}
	if call.FrequencyPenalty != nil {
		params.FrequencyPenalty = param.NewOpt(*call.FrequencyPenalty)
	}
	if call.PresencePenalty != nil {
		params.PresencePenalty = param.NewOpt(*call.PresencePenalty)
	}

	if isReasoningModel(o.modelID) {
		// remove unsupported settings for reasoning models
		// see https://platform.openai.com/docs/guides/reasoning#limitations
		if call.Temperature != nil {
			params.Temperature = param.Opt[float64]{}
			warnings = append(warnings, fantasy.CallWarning{
				Type:    fantasy.CallWarningTypeUnsupportedSetting,
				Setting: "temperature",
				Details: "temperature is not supported for reasoning models",
			})
		}
		if call.TopP != nil {
			params.TopP = param.Opt[float64]{}
			warnings = append(warnings, fantasy.CallWarning{
				Type:    fantasy.CallWarningTypeUnsupportedSetting,
				Setting: "TopP",
				Details: "TopP is not supported for reasoning models",
			})
		}
		if call.FrequencyPenalty != nil {
			params.FrequencyPenalty = param.Opt[float64]{}
			warnings = append(warnings, fantasy.CallWarning{
				Type:    fantasy.CallWarningTypeUnsupportedSetting,
				Setting: "FrequencyPenalty",
				Details: "FrequencyPenalty is not supported for reasoning models",
			})
		}
		if call.PresencePenalty != nil {
			params.PresencePenalty = param.Opt[float64]{}
			warnings = append(warnings, fantasy.CallWarning{
				Type:    fantasy.CallWarningTypeUnsupportedSetting,
				Setting: "PresencePenalty",
				Details: "PresencePenalty is not supported for reasoning models",
			})
		}

		// reasoning models use max_completion_tokens instead of max_tokens
		if call.MaxOutputTokens != nil {
			if !params.MaxCompletionTokens.Valid() {
				params.MaxCompletionTokens = param.NewOpt(*call.MaxOutputTokens)
			}
			params.MaxTokens = param.Opt[int64]{}
		}
	}

	// Handle search preview models
	if isSearchPreviewModel(o.modelID) {
		if call.Temperature != nil {
			params.Temperature = param.Opt[float64]{}
			warnings = append(warnings, fantasy.CallWarning{
				Type:    fantasy.CallWarningTypeUnsupportedSetting,
				Setting: "temperature",
				Details: "temperature is not supported for the search preview models and has been removed.",
			})
		}
	}

	optionsWarnings, err := o.prepareCallFunc(o, params, call)
	if err != nil {
		return nil, nil, err
	}

	if len(optionsWarnings) > 0 {
		warnings = append(warnings, optionsWarnings...)
	}

	params.Messages = messages
	params.Model = o.modelID

	if len(call.Tools) > 0 {
		tools, toolChoice, toolWarnings := toOpenAiTools(call.Tools, call.ToolChoice)
		params.Tools = tools
		if toolChoice != nil {
			params.ToolChoice = *toolChoice
		}
		warnings = append(warnings, toolWarnings...)
	}
	return params, warnings, nil
}

// Generate implements fantasy.LanguageModel.
func (o languageModel) Generate(ctx context.Context, call fantasy.Call) (*fantasy.Response, error) {
	capture := responseCapture{}
	params, warnings, err := o.prepareParams(call)
	if err != nil {
		return nil, err
	}
	response, err := o.client.Chat.Completions.New(ctx, *params, capture.requestOptions(o.headerFunc, append(callUARequestOptions(call), callHeadersRequestOptions(call)...))...)
	if err != nil {
		return nil, toProviderErr(err)
	}
	if response == nil {
		return nil, &fantasy.Error{Title: "no response", Message: "provider returned nil response"}
	}

	if len(response.Choices) == 0 {
		return nil, &fantasy.Error{Title: "no response", Message: "no response generated"}
	}
	choice := response.Choices[0]
	content := make([]fantasy.Content, 0, 1+len(choice.Message.ToolCalls)+len(choice.Message.Annotations))
	text := choice.Message.Content
	if text != "" {
		content = append(content, fantasy.TextContent{
			Text: text,
		})
	}
	if o.extraContentFunc != nil {
		extraContent := o.extraContentFunc(choice)
		content = append(content, extraContent...)
	}

	usage, providerMetadata := o.usageFunc(*response)
	providerMetadata = o.applyHeaders(capture.header(), providerMetadata)

	mappedFinishReason := o.mapFinishReasonFunc(choice.FinishReason)
	// Terminal reasons that can cut output mid-call — length,
	// content_filter, provider errors — must not be rewritten into a
	// tool-call turn: dispatching their partial calls executes truncated
	// input (CHARM-2020).
	suppressedToolCalls := len(choice.Message.ToolCalls) > 0 &&
		(mappedFinishReason == fantasy.FinishReasonLength ||
			mappedFinishReason == fantasy.FinishReasonContentFilter ||
			mappedFinishReason == fantasy.FinishReasonError)
	if len(choice.Message.ToolCalls) > 0 && !suppressedToolCalls {
		mappedFinishReason = fantasy.FinishReasonToolCalls
	}
	if suppressedToolCalls {
		warnings = append(warnings, fantasy.CallWarning{
			Type:    fantasy.CallWarningTypeOther,
			Message: "tool calls were returned but the turn ended abnormally (token limit, content filter, or provider error); arguments may be truncated",
		})
	}

	// Suppress truncated tool-call content so agents don't dispatch
	// calls with incomplete arguments.
	if !suppressedToolCalls {
		for _, tc := range choice.Message.ToolCalls {
			toolCallID := tc.ID
			content = append(content, fantasy.ToolCallContent{
				ProviderExecuted: false,
				ToolCallID:       toolCallID,
				ToolName:         tc.Function.Name,
				Input:            tc.Function.Arguments,
			})
		}
	}
	for _, annotation := range choice.Message.Annotations {
		if annotation.Type == "url_citation" {
			content = append(content, fantasy.SourceContent{
				SourceType: fantasy.SourceTypeURL,
				ID:         uuid.NewString(),
				URL:        annotation.URLCitation.URL,
				Title:      annotation.URLCitation.Title,
			})
		}
	}

	return &fantasy.Response{
		Content:      content,
		Usage:        usage,
		FinishReason: mappedFinishReason,
		ProviderMetadata: fantasy.ProviderMetadata{
			Name: providerMetadata,
		},
		Warnings: warnings,
	}, nil
}

// Stream implements fantasy.LanguageModel.
func (o languageModel) Stream(ctx context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
	capture := responseCapture{}
	params, warnings, err := o.prepareParams(call)
	if err != nil {
		return nil, err
	}

	params.StreamOptions = openai.ChatCompletionStreamOptionsParam{
		IncludeUsage: openai.Bool(true),
	}

	stream := o.client.Chat.Completions.NewStreaming(ctx, *params, capture.requestOptions(o.headerFunc, append(callUARequestOptions(call), callHeadersRequestOptions(call)...))...)
	isActiveText := false
	toolCalls := make(map[int64]streamToolCall)
	nextUnindexedKey := firstUnindexedToolCallKey
	// latestKey tracks the most recently created or appended call (indexed or
	// not); its starting key is unused until the first call is created.
	latestKey := firstUnindexedToolCallKey
	// toolCallKeysByWireID maps each provider-sent id to the key of the first
	// call created with it (indexed or index-less); synthesized tool-call-N
	// fallback ids are never stored and existing entries are not overwritten.
	toolCallKeysByWireID := make(map[string]int64)

	providerMetadata := fantasy.ProviderMetadata{
		Name: &ProviderMetadata{},
	}
	acc := openai.ChatCompletionAccumulator{}
	extraContext := make(map[string]any)
	var usage fantasy.Usage
	var finishReason string
	return func(yield func(fantasy.StreamPart) bool) {
		var receivedAt time.Time
		emit := yield
		yield = func(part fantasy.StreamPart) bool {
			part.ReceivedAt = receivedAt
			return emit(part)
		}
		if len(warnings) > 0 {
			if !yield(fantasy.StreamPart{
				Type:     fantasy.StreamPartTypeWarnings,
				Warnings: warnings,
			}) {
				return
			}
		}
		for stream.Next() {
			if receivedAt.IsZero() {
				receivedAt = time.Now()
			}
			chunk := stream.Current()
			acc.AddChunk(chunk)
			usage, providerMetadata = o.streamUsageFunc(chunk, extraContext, providerMetadata)
			if len(chunk.Choices) == 0 {
				continue
			}
			// The extra hook receives the whole chunk and iterates choices
			// itself; calling it per choice would duplicate its events once
			// per additional choice. It must run before the content/tool
			// loop: when a batching host puts the reasoning tail and the
			// first content/tool-call token in the same delta, the reasoning
			// belongs before that content — yielding it after inverts the
			// part order and breaks block-based consumers.
			if o.streamExtraFunc != nil {
				updatedContext, shouldContinue := o.streamExtraFunc(chunk, yield, extraContext)
				if !shouldContinue {
					return
				}
				extraContext = updatedContext
			}
			for _, choice := range chunk.Choices {
				if choice.FinishReason != "" {
					finishReason = choice.FinishReason
				}
				if choice.Delta.Content != "" {
					if !isActiveText {
						isActiveText = true
						if !yield(fantasy.StreamPart{
							Type: fantasy.StreamPartTypeTextStart,
							ID:   "0",
						}) {
							return
						}
					}
					if !yield(fantasy.StreamPart{
						Type:  fantasy.StreamPartTypeTextDelta,
						ID:    "0",
						Delta: choice.Delta.Content,
					}) {
						return
					}
				}
				if len(choice.Delta.ToolCalls) > 0 {
					if isActiveText {
						isActiveText = false
						if !yield(fantasy.StreamPart{
							Type: fantasy.StreamPartTypeTextEnd,
							ID:   "0",
						}) {
							return
						}
					}

					for _, toolCallDelta := range choice.Delta.ToolCalls {
						fallbackNumber := toolCallDelta.Index

						// Omitted tool_calls[].index decodes as 0. Route index-less entries in
						// order: a provider-sent id matching an earlier call continues that
						// call; a nameless entry continues latestKey when one exists; otherwise
						// the entry takes a fresh key outside the wire-index range for the
						// new-call path. Continuing appends arguments only. This assumes the
						// standard delta shape where a call's first delta carries its name and
						// id and later deltas carry neither; any id-less entry that repeats a
						// function name starts a new call (dispatched with "{}" if its
						// arguments are empty).
						if !toolCallDelta.JSON.Index.Valid() {
							_, hasLatest := toolCalls[latestKey]
							if key, ok := toolCallKeysByWireID[toolCallDelta.ID]; ok {
								toolCallDelta.Index = key
							} else if hasLatest && toolCallDelta.Function.Name == "" {
								toolCallDelta.Index = latestKey
							} else {
								// Advance only after a call is stored so a skipped empty
								// delta consumes no fallback number.
								if _, used := toolCalls[nextUnindexedKey]; used {
									nextUnindexedKey++
								}
								toolCallDelta.Index = nextUnindexedKey
								fallbackNumber = nextUnindexedKey - firstUnindexedToolCallKey
							}
						}

						if existingToolCall, ok := toolCalls[toolCallDelta.Index]; ok {
							if toolCallDelta.Function.Arguments != "" {
								existingToolCall.arguments += toolCallDelta.Function.Arguments
								if !yield(fantasy.StreamPart{
									Type:  fantasy.StreamPartTypeToolInputDelta,
									ID:    existingToolCall.id,
									Delta: toolCallDelta.Function.Arguments,
								}) {
									return
								}
								latestKey = toolCallDelta.Index
							}
							toolCalls[toolCallDelta.Index] = existingToolCall
						} else {
							// Some provider like Ollama may send empty tool calls or miss some fields.
							// We'll skip when we don't have enough info and also assume sane defaults.
							if toolCallDelta.Function.Name == "" && toolCallDelta.Function.Arguments == "" {
								continue
							}
							toolCallDelta.Type = cmp.Or(toolCallDelta.Type, "function")
							wireID := toolCallDelta.ID
							toolCallDelta.ID = cmp.Or(toolCallDelta.ID, fmt.Sprintf("tool-call-%d", fallbackNumber))

							if toolCallDelta.Type != "function" {
								yield(fantasy.StreamPart{
									Type:  fantasy.StreamPartTypeError,
									Error: &fantasy.Error{Title: "invalid provider response", Message: "expected 'function' type."},
								})
								return
							}

							if !yield(fantasy.StreamPart{
								Type:         fantasy.StreamPartTypeToolInputStart,
								ID:           toolCallDelta.ID,
								ToolCallName: toolCallDelta.Function.Name,
							}) {
								return
							}
							toolCalls[toolCallDelta.Index] = streamToolCall{
								id:        toolCallDelta.ID,
								name:      toolCallDelta.Function.Name,
								arguments: toolCallDelta.Function.Arguments,
							}
							latestKey = toolCallDelta.Index
							if _, seen := toolCallKeysByWireID[wireID]; wireID != "" && !seen {
								toolCallKeysByWireID[wireID] = toolCallDelta.Index
							}

							if toolCallDelta.Function.Arguments != "" {
								if !yield(fantasy.StreamPart{
									Type:  fantasy.StreamPartTypeToolInputDelta,
									ID:    toolCallDelta.ID,
									Delta: toolCallDelta.Function.Arguments,
								}) {
									return
								}
							}
							continue
						}
					}
				}
			}
			for _, choice := range chunk.Choices {
				if annotations := parseAnnotationsFromDelta(choice.Delta); len(annotations) > 0 {
					for _, annotation := range annotations {
						if annotation.Type == "url_citation" {
							if !yield(fantasy.StreamPart{
								Type:       fantasy.StreamPartTypeSource,
								ID:         uuid.NewString(),
								SourceType: fantasy.SourceTypeURL,
								URL:        annotation.URLCitation.URL,
								Title:      annotation.URLCitation.Title,
							}) {
								return
							}
						}
					}
				}
			}
		}
		err := stream.Err()
		if err == nil || errors.Is(err, io.EOF) {
			if isActiveText {
				isActiveText = false
				if !yield(fantasy.StreamPart{
					Type: fantasy.StreamPartTypeTextEnd,
					ID:   "0",
				}) {
					return
				}
			}

			// Evaluate the finish reason before emitting tool calls so we can
			// suppress them when the response was truncated (finish_reason=length).
			// Emitting partial tool calls causes agents to dispatch them with
			// invalid arguments before seeing the terminal reason.
			mappedFinishReason := o.mapFinishReasonFunc(finishReason)

			// "Tool calls were seen" is not proof of a complete turn. Infer a
			// tool-call turn only when the upstream said tool_calls/function_call
			// explicitly (kept verbatim by the mapper) or sent no finish reason
			// at all and every accumulated call's arguments parse as complete
			// JSON. Terminal reasons that can cut output mid-call — length,
			// content_filter, provider errors — must never be rewritten into a
			// tool-call turn: dispatching their partial calls executes truncated
			// input (CHARM-2020).
			var missingFinishWithBadArgs bool
			var missingFinish bool
			if finishReason == "" && len(toolCalls) > 0 {
				missingFinish = true
				for _, tc := range toolCalls {
					// A call with no arguments was cut before any argument
					// arrived; filling in "{}" would invent arguments the model
					// never sent.
					if tc.arguments == "" || !json.Valid([]byte(tc.arguments)) {
						missingFinishWithBadArgs = true
						break
					}
				}
			}

			if finishReason == "" && len(acc.Choices) > 0 && !missingFinishWithBadArgs {
				if len(acc.Choices[0].Message.ToolCalls) > 0 {
					mappedFinishReason = fantasy.FinishReasonToolCalls
				}
			}
			suppressedWithToolCalls := (mappedFinishReason == fantasy.FinishReasonLength ||
				mappedFinishReason == fantasy.FinishReasonError ||
				mappedFinishReason == fantasy.FinishReasonContentFilter ||
				missingFinishWithBadArgs) && len(toolCalls) > 0

			// A cut stream with unusable partial calls errors out before the
			// finalizer runs: emitting ToolInputEnd after backfilling "{}" would
			// present fabricated completed input to consumers (CHARM-2020).
			if missingFinishWithBadArgs {
				err := ctx.Err()
				if err == nil {
					err = fantasy.NewIncompleteStreamError()
				}
				yield(fantasy.StreamPart{
					Type:  fantasy.StreamPartTypeError,
					Error: err,
				})
				return
			}

			// Finalize tool calls in key order (index-less calls in arrival
			// order, then indexed calls by wire index). When truncated,
			// skip ToolCall parts to prevent agents from dispatching calls
			// with incomplete arguments.
			indices := make([]int64, 0, len(toolCalls))
			for idx := range toolCalls {
				indices = append(indices, idx)
			}
			slices.Sort(indices)
			for _, idx := range indices {
				tc := toolCalls[idx]
				if !tc.hasFinished {
					if tc.arguments == "" {
						tc.arguments = "{}"
						toolCalls[idx] = tc
					}
					if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeToolInputEnd, ID: tc.id}) {
						return
					}
				}
				if !suppressedWithToolCalls {
					if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeToolCall, ID: tc.id, ToolCallName: tc.name, ToolCallInput: tc.arguments}) {
						return
					}
				}
				tc.hasFinished = true
				toolCalls[idx] = tc
			}

			if len(acc.Choices) > 0 {
				choice := acc.Choices[0]
				providerMetadata = o.streamProviderMetadataFunc(choice, providerMetadata)

				for _, annotation := range choice.Message.Annotations {
					if annotation.Type == "url_citation" {
						if !yield(fantasy.StreamPart{
							Type:       fantasy.StreamPartTypeSource,
							ID:         acc.ID,
							SourceType: fantasy.SourceTypeURL,
							URL:        annotation.URLCitation.URL,
							Title:      annotation.URLCitation.Title,
						}) {
							return
						}
					}
				}
			}
			// Truncated stream: upstream closed without finish_reason and we
			// can't infer a tool-call turn. Surface as a retryable error so
			// the retry middleware re-runs the step.
			if finishReason == "" && mappedFinishReason != fantasy.FinishReasonToolCalls {
				err := ctx.Err()
				if err == nil {
					err = fantasy.NewIncompleteStreamError()
				}
				yield(fantasy.StreamPart{
					Type:  fantasy.StreamPartTypeError,
					Error: err,
				})
				return
			}
			if missingFinish && !missingFinishWithBadArgs {
				yield(fantasy.StreamPart{
					Type: fantasy.StreamPartTypeWarnings,
					Warnings: []fantasy.CallWarning{{
						Type:    fantasy.CallWarningTypeOther,
						Message: "stream ended without finish_reason; assuming tool-call turn",
					}},
				})
			}
			if suppressedWithToolCalls && !missingFinishWithBadArgs {
				yield(fantasy.StreamPart{
					Type: fantasy.StreamPartTypeWarnings,
					Warnings: []fantasy.CallWarning{{
						Type:            fantasy.CallWarningTypeOther,
						Message:         "tool calls were returned but the turn ended abnormally (token limit, content filter, or provider error); arguments may be truncated",
						RawFinishReason: finishReason,
					}},
				})
			} else if warning := AbnormalFinishWarning(finishReason, mappedFinishReason); warning != nil {
				// An abnormal or unrecognized finish on a turn that produced
				// only text (no tool calls) is otherwise indistinguishable from
				// a complete answer: the stream ends with a normal Finish part
				// and no error. Warn so consumers can tell a truncated answer
				// apart from a complete one without checking the finish reason
				// themselves.
				yield(fantasy.StreamPart{
					Type:     fantasy.StreamPartTypeWarnings,
					Warnings: []fantasy.CallWarning{*warning},
				})
			}
			o.applyHeadersStream(capture.header(), &providerMetadata)
			yield(fantasy.StreamPart{
				Type:             fantasy.StreamPartTypeFinish,
				Usage:            usage,
				FinishReason:     mappedFinishReason,
				ProviderMetadata: providerMetadata,
			})
			return
		} else { //nolint: revive
			yield(fantasy.StreamPart{
				Type:  fantasy.StreamPartTypeError,
				Error: toProviderErr(err),
			})
			return
		}
	}, nil
}

func isSearchPreviewModel(modelID string) bool {
	return strings.Contains(modelID, "search-preview")
}

func toOpenAiTools(tools []fantasy.Tool, toolChoice *fantasy.ToolChoice) (openAiTools []openai.ChatCompletionToolUnionParam, openAiToolChoice *openai.ChatCompletionToolChoiceOptionUnionParam, warnings []fantasy.CallWarning) {
	for _, tool := range tools {
		if tool.GetType() == fantasy.ToolTypeFunction {
			ft, ok := tool.(fantasy.FunctionTool)
			if !ok {
				continue
			}
			openAiTools = append(openAiTools, openai.ChatCompletionToolUnionParam{
				OfFunction: &openai.ChatCompletionFunctionToolParam{
					Function: shared.FunctionDefinitionParam{
						Name:        ft.Name,
						Description: param.NewOpt(ft.Description),
						Parameters:  openai.FunctionParameters(ft.InputSchema),
						Strict:      param.NewOpt(false),
					},
					Type: "function",
				},
			})
			continue
		}

		warnings = append(warnings, fantasy.CallWarning{
			Type:    fantasy.CallWarningTypeUnsupportedTool,
			Tool:    tool,
			Message: "tool is not supported",
		})
	}
	if toolChoice == nil {
		return openAiTools, openAiToolChoice, warnings
	}

	switch *toolChoice {
	case fantasy.ToolChoiceAuto:
		openAiToolChoice = &openai.ChatCompletionToolChoiceOptionUnionParam{
			OfAuto: param.NewOpt("auto"),
		}
	case fantasy.ToolChoiceNone:
		openAiToolChoice = &openai.ChatCompletionToolChoiceOptionUnionParam{
			OfAuto: param.NewOpt("none"),
		}
	case fantasy.ToolChoiceRequired:
		openAiToolChoice = &openai.ChatCompletionToolChoiceOptionUnionParam{
			OfAuto: param.NewOpt("required"),
		}
	default:
		openAiToolChoice = &openai.ChatCompletionToolChoiceOptionUnionParam{
			OfFunctionToolChoice: &openai.ChatCompletionNamedToolChoiceParam{
				Type: "function",
				Function: openai.ChatCompletionNamedToolChoiceFunctionParam{
					Name: string(*toolChoice),
				},
			},
		}
	}
	return openAiTools, openAiToolChoice, warnings
}

// parseAnnotationsFromDelta parses annotations from the raw JSON of a delta.
func parseAnnotationsFromDelta(delta openai.ChatCompletionChunkChoiceDelta) []openai.ChatCompletionMessageAnnotation {
	var annotations []openai.ChatCompletionMessageAnnotation

	// Parse the raw JSON to extract annotations
	var deltaData map[string]any
	if err := json.Unmarshal([]byte(delta.RawJSON()), &deltaData); err != nil {
		return annotations
	}

	// Check if annotations exist in the delta
	if annotationsData, ok := deltaData["annotations"].([]any); ok {
		for _, annotationData := range annotationsData {
			if annotationMap, ok := annotationData.(map[string]any); ok {
				if annotationType, ok := annotationMap["type"].(string); ok && annotationType == "url_citation" {
					if urlCitationData, ok := annotationMap["url_citation"].(map[string]any); ok {
						url, urlOk := urlCitationData["url"].(string)
						title, titleOk := urlCitationData["title"].(string)
						if urlOk && titleOk {
							annotation := openai.ChatCompletionMessageAnnotation{
								Type: "url_citation",
								URLCitation: openai.ChatCompletionMessageAnnotationURLCitation{
									URL:   url,
									Title: title,
								},
							}
							annotations = append(annotations, annotation)
						}
					}
				}
			}
		}
	}

	return annotations
}

// GenerateObject implements fantasy.LanguageModel.
func (o languageModel) GenerateObject(ctx context.Context, call fantasy.ObjectCall) (*fantasy.ObjectResponse, error) {
	switch o.objectMode {
	case fantasy.ObjectModeText:
		return object.GenerateWithText(ctx, o, call)
	case fantasy.ObjectModeTool:
		return object.GenerateWithTool(ctx, o, call)
	default:
		return o.generateObjectWithJSONMode(ctx, call)
	}
}

// StreamObject implements fantasy.LanguageModel.
func (o languageModel) StreamObject(ctx context.Context, call fantasy.ObjectCall) (fantasy.ObjectStreamResponse, error) {
	switch o.objectMode {
	case fantasy.ObjectModeTool:
		return object.StreamWithTool(ctx, o, call)
	case fantasy.ObjectModeText:
		return object.StreamWithText(ctx, o, call)
	default:
		return o.streamObjectWithJSONMode(ctx, call)
	}
}

func (o languageModel) generateObjectWithJSONMode(ctx context.Context, call fantasy.ObjectCall) (*fantasy.ObjectResponse, error) {
	jsonSchemaMap := schema.ToMap(call.Schema)

	addAdditionalPropertiesFalse(jsonSchemaMap)

	schemaName := call.SchemaName
	if schemaName == "" {
		schemaName = "response"
	}

	fantasyCall := fantasy.Call{
		Prompt:           call.Prompt,
		MaxOutputTokens:  call.MaxOutputTokens,
		Temperature:      call.Temperature,
		TopP:             call.TopP,
		PresencePenalty:  call.PresencePenalty,
		FrequencyPenalty: call.FrequencyPenalty,
		ProviderOptions:  call.ProviderOptions,
	}

	params, warnings, err := o.prepareParams(fantasyCall)
	if err != nil {
		return nil, err
	}

	params.ResponseFormat = openai.ChatCompletionNewParamsResponseFormatUnion{
		OfJSONSchema: &shared.ResponseFormatJSONSchemaParam{
			JSONSchema: shared.ResponseFormatJSONSchemaJSONSchemaParam{
				Name:        schemaName,
				Description: param.NewOpt(call.SchemaDescription),
				Schema:      jsonSchemaMap,
				Strict:      param.NewOpt(true),
			},
		},
	}

	response, err := o.client.Chat.Completions.New(ctx, *params, append(objectCallUARequestOptions(call), objectCallHeadersRequestOptions(call)...)...)
	if err != nil {
		return nil, toProviderErr(err)
	}
	if len(response.Choices) == 0 {
		usage, _ := o.usageFunc(*response)
		return nil, &fantasy.NoObjectGeneratedError{
			RawText:      "",
			ParseError:   fmt.Errorf("no choices in response"),
			Usage:        usage,
			FinishReason: fantasy.FinishReasonUnknown,
		}
	}

	choice := response.Choices[0]
	jsonText := choice.Message.Content

	var obj any
	if call.RepairText != nil {
		obj, err = schema.ParseAndValidateWithRepair(ctx, jsonText, call.Schema, call.RepairText)
	} else {
		obj, err = schema.ParseAndValidate(jsonText, call.Schema)
	}

	usage, _ := o.usageFunc(*response)
	finishReason := o.mapFinishReasonFunc(choice.FinishReason)

	if err != nil {
		if nogErr, ok := err.(*fantasy.NoObjectGeneratedError); ok {
			nogErr.Usage = usage
			nogErr.FinishReason = finishReason
		}
		return nil, err
	}

	return &fantasy.ObjectResponse{
		Object:       obj,
		RawText:      jsonText,
		Usage:        usage,
		FinishReason: finishReason,
		Warnings:     warnings,
	}, nil
}

func (o languageModel) streamObjectWithJSONMode(ctx context.Context, call fantasy.ObjectCall) (fantasy.ObjectStreamResponse, error) {
	jsonSchemaMap := schema.ToMap(call.Schema)

	addAdditionalPropertiesFalse(jsonSchemaMap)

	schemaName := call.SchemaName
	if schemaName == "" {
		schemaName = "response"
	}

	fantasyCall := fantasy.Call{
		Prompt:           call.Prompt,
		MaxOutputTokens:  call.MaxOutputTokens,
		Temperature:      call.Temperature,
		TopP:             call.TopP,
		PresencePenalty:  call.PresencePenalty,
		FrequencyPenalty: call.FrequencyPenalty,
		ProviderOptions:  call.ProviderOptions,
	}

	params, warnings, err := o.prepareParams(fantasyCall)
	if err != nil {
		return nil, err
	}

	params.ResponseFormat = openai.ChatCompletionNewParamsResponseFormatUnion{
		OfJSONSchema: &shared.ResponseFormatJSONSchemaParam{
			JSONSchema: shared.ResponseFormatJSONSchemaJSONSchemaParam{
				Name:        schemaName,
				Description: param.NewOpt(call.SchemaDescription),
				Schema:      jsonSchemaMap,
				Strict:      param.NewOpt(true),
			},
		},
	}

	params.StreamOptions = openai.ChatCompletionStreamOptionsParam{
		IncludeUsage: openai.Bool(true),
	}

	stream := o.client.Chat.Completions.NewStreaming(ctx, *params, append(objectCallUARequestOptions(call), objectCallHeadersRequestOptions(call)...)...)

	return func(yield func(fantasy.ObjectStreamPart) bool) {
		if len(warnings) > 0 {
			if !yield(fantasy.ObjectStreamPart{
				Type:     fantasy.ObjectStreamPartTypeObject,
				Warnings: warnings,
			}) {
				return
			}
		}

		var accumulated string
		var lastParsedObject any
		var usage fantasy.Usage
		var finishReason fantasy.FinishReason
		var sawFinishReason bool
		var providerMetadata fantasy.ProviderMetadata

		for stream.Next() {
			chunk := stream.Current()

			// Update usage
			usage, providerMetadata = o.streamUsageFunc(chunk, make(map[string]any), providerMetadata)

			if len(chunk.Choices) == 0 {
				continue
			}

			choice := chunk.Choices[0]
			if choice.FinishReason != "" {
				finishReason = o.mapFinishReasonFunc(choice.FinishReason)
				sawFinishReason = true
			}

			if choice.Delta.Content != "" {
				accumulated += choice.Delta.Content

				obj, state, parseErr := schema.ParsePartialJSON(accumulated)

				if state == schema.ParseStateSuccessful || state == schema.ParseStateRepaired {
					if err := schema.ValidateAgainstSchema(obj, call.Schema); err == nil {
						if !reflect.DeepEqual(obj, lastParsedObject) {
							if !yield(fantasy.ObjectStreamPart{
								Type:   fantasy.ObjectStreamPartTypeObject,
								Object: obj,
							}) {
								return
							}
							lastParsedObject = obj
						}
					}
				}

				if state == schema.ParseStateFailed && call.RepairText != nil {
					repairedText, repairErr := call.RepairText(ctx, accumulated, parseErr)
					if repairErr == nil {
						obj2, state2, _ := schema.ParsePartialJSON(repairedText)
						if (state2 == schema.ParseStateSuccessful || state2 == schema.ParseStateRepaired) &&
							schema.ValidateAgainstSchema(obj2, call.Schema) == nil {
							if !reflect.DeepEqual(obj2, lastParsedObject) {
								if !yield(fantasy.ObjectStreamPart{
									Type:   fantasy.ObjectStreamPartTypeObject,
									Object: obj2,
								}) {
									return
								}
								lastParsedObject = obj2
							}
						}
					}
				}
			}
		}

		err := stream.Err()
		if err != nil && !errors.Is(err, io.EOF) {
			yield(fantasy.ObjectStreamPart{
				Type:  fantasy.ObjectStreamPartTypeError,
				Error: toProviderErr(err),
			})
			return
		}

		if !sawFinishReason {
			err := ctx.Err()
			if err == nil {
				err = fantasy.NewIncompleteStreamError()
			}
			yield(fantasy.ObjectStreamPart{
				Type:  fantasy.ObjectStreamPartTypeError,
				Error: err,
			})
			return
		}

		if lastParsedObject != nil {
			yield(fantasy.ObjectStreamPart{
				Type:             fantasy.ObjectStreamPartTypeFinish,
				Usage:            usage,
				FinishReason:     finishReason,
				ProviderMetadata: providerMetadata,
			})
		} else {
			yield(fantasy.ObjectStreamPart{
				Type: fantasy.ObjectStreamPartTypeError,
				Error: &fantasy.NoObjectGeneratedError{
					RawText:      accumulated,
					ParseError:   fmt.Errorf("no valid object generated in stream"),
					Usage:        usage,
					FinishReason: finishReason,
				},
			})
		}
	}, nil
}

// addAdditionalPropertiesFalse recursively adds "additionalProperties": false to all object schemas.
// This is required by OpenAI's strict mode for structured outputs.
func addAdditionalPropertiesFalse(schema map[string]any) {
	if schema["type"] == "object" {
		if _, hasAdditional := schema["additionalProperties"]; !hasAdditional {
			schema["additionalProperties"] = false
		}

		// Recursively process nested properties
		if properties, ok := schema["properties"].(map[string]any); ok {
			for _, propValue := range properties {
				if propSchema, ok := propValue.(map[string]any); ok {
					addAdditionalPropertiesFalse(propSchema)
				}
			}
		}
	}

	// Handle array items
	if items, ok := schema["items"].(map[string]any); ok {
		addAdditionalPropertiesFalse(items)
	}
}
