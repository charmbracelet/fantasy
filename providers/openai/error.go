package openai

import (
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"charm.land/fantasy"
	"github.com/charmbracelet/openai-go"
	"github.com/charmbracelet/openai-go/packages/ssestream"
)

var (
	openaiContextPattern        = regexp.MustCompile(`maximum context length (?:is|of) (\d+) tokens.*?(?:resulted in|requested) ~?(\d+) tokens`)
	alibabaContextPattern       = regexp.MustCompile(`Range of input length should be \[\d+,\s*(\d+)\]`)
	basetenContextPattern       = regexp.MustCompile(`Input length (\d+) exceeds the maximum allowed input length of (\d+) tokens`)
	fireworksContextPattern     = regexp.MustCompile(`The prompt is too long:\s*(\d+),\s*model maximum context length:\s*(\d+)`)
	parasailOneContextPattern   = regexp.MustCompile(`maximum context length is (\d+) tokens, but the prompt contains (\d+) input tokens`)
	parasailTwoContextPattern   = regexp.MustCompile(`maximum context length is (\d+) tokens\. However, you requested \d+ output tokens and your prompt contains at least (\d+) input tokens`)
	parasailThreeContextPattern = regexp.MustCompile(`maximum context length is (\d+) tokens\. However, your prompt contains (?:at least )?(\d+) input tokens, which exceeds this limit`)
	vercelContextPattern        = regexp.MustCompile(`Input too long:\s*(\d+)\s*input tokens,\s*limit is\s*(\d+)`)
)

func toProviderErr(err error) error {
	if apiErr, ok := errors.AsType[*openai.Error](err); ok {
		message := toProviderErrMessage(apiErr)
		providerErr := &fantasy.ProviderError{
			Title:           cmp.Or(fantasy.ErrorTitleForStatusCode(apiErr.StatusCode), "provider request failed"),
			Message:         message,
			Cause:           apiErr,
			URL:             apiErr.Request.URL.String(),
			StatusCode:      apiErr.StatusCode,
			RequestBody:     apiErr.DumpRequest(true),
			ResponseHeaders: toHeaderMap(apiErr.Response.Header),
			ResponseBody:    apiErr.DumpResponse(true),
			ErrorType:       cmp.Or(apiErr.Type, apiErr.Code),
			RetryPolicy:     classifyRetryPolicy(apiErr),
			RequestID:       apiErr.Response.Header.Get("x-request-id"),
		}

		parseContextTooLargeError(message, providerErr)

		return providerErr
	}

	// Mid-stream SSE error events surface as *ssestream.StreamError, not
	// *openai.Error, so they need their own classification path.
	if streamErr, ok := errors.AsType[*ssestream.StreamError](err); ok {
		return toProviderErrFromStreamError(streamErr)
	}

	// Wrap transient transport failures so `.IsRetryable()` works.
	return fantasy.WrapTransportError(err)
}

// classifyRetryPolicy distinguishes Z.AI account errors from temporary 429s.
func classifyRetryPolicy(err *openai.Error) fantasy.RetryPolicy {
	if err.StatusCode != http.StatusTooManyRequests {
		return fantasy.RetryDefault
	}
	switch strings.ToLower(err.Request.URL.Hostname()) {
	case "api.z.ai", "open.bigmodel.cn":
	default:
		return fantasy.RetryDefault
	}
	switch err.Code {
	// Balance, subscription, model access, usage restrictions, or key
	// changes require account action.
	case "1113", "1309", "1311", "1313", "1314", "1315":
		return fantasy.RetryNever
	// Usage windows and overage spending limits have a reset time.
	case "1308", "1310", "1316", "1317", "1318", "1319", "1320", "1321":
		return fantasy.RetryWithHint
	default:
		return fantasy.RetryDefault
	}
}

// streamErrorEnvelope mirrors the OpenAI-standard error envelope
// (`{"error": {"code", "message", "type"}}`) that arrives as an in-band
// SSE event on stream failure.
type streamErrorEnvelope struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error"`
}

func toProviderErrFromStreamError(streamErr *ssestream.StreamError) *fantasy.ProviderError {
	var envelope streamErrorEnvelope
	_ = json.Unmarshal(streamErr.Event.Data, &envelope) // best-effort; falls back to the raw message on parse failure.

	errType := cmp.Or(envelope.Error.Type, envelope.Error.Code)

	return &fantasy.ProviderError{
		Title:          "stream error",
		Message:        cmp.Or(envelope.Error.Message, streamErr.Message),
		Cause:          streamErr,
		ResponseBody:   streamErr.Event.Data,
		ErrorType:      errType,
		TransientError: fantasy.TransientStreamErrorTypes[errType],
	}
}

func parseContextTooLargeError(message string, providerErr *fantasy.ProviderError) {
	if matches := openaiContextPattern.FindStringSubmatch(message); matches != nil {
		providerErr.ContextTooLargeErr = true
		providerErr.ContextMaxTokens, _ = strconv.Atoi(matches[1])
		providerErr.ContextUsedTokens, _ = strconv.Atoi(matches[2])
		return
	}
	if matches := alibabaContextPattern.FindStringSubmatch(message); matches != nil {
		providerErr.ContextTooLargeErr = true
		providerErr.ContextMaxTokens, _ = strconv.Atoi(matches[1])
		return
	}
	if matches := basetenContextPattern.FindStringSubmatch(message); matches != nil {
		providerErr.ContextTooLargeErr = true
		providerErr.ContextUsedTokens, _ = strconv.Atoi(matches[1])
		providerErr.ContextMaxTokens, _ = strconv.Atoi(matches[2])
		return
	}
	if matches := fireworksContextPattern.FindStringSubmatch(message); matches != nil {
		providerErr.ContextTooLargeErr = true
		providerErr.ContextUsedTokens, _ = strconv.Atoi(matches[1])
		providerErr.ContextMaxTokens, _ = strconv.Atoi(matches[2])
		return
	}
	if matches := parasailOneContextPattern.FindStringSubmatch(message); matches != nil {
		providerErr.ContextTooLargeErr = true
		providerErr.ContextMaxTokens, _ = strconv.Atoi(matches[1])
		providerErr.ContextUsedTokens, _ = strconv.Atoi(matches[2])
		return
	}
	if matches := parasailTwoContextPattern.FindStringSubmatch(message); matches != nil {
		providerErr.ContextTooLargeErr = true
		providerErr.ContextMaxTokens, _ = strconv.Atoi(matches[1])
		providerErr.ContextUsedTokens, _ = strconv.Atoi(matches[2])
		return
	}
	if matches := parasailThreeContextPattern.FindStringSubmatch(message); matches != nil {
		providerErr.ContextTooLargeErr = true
		providerErr.ContextMaxTokens, _ = strconv.Atoi(matches[1])
		providerErr.ContextUsedTokens, _ = strconv.Atoi(matches[2])
		return
	}
	if matches := vercelContextPattern.FindStringSubmatch(message); matches != nil {
		providerErr.ContextTooLargeErr = true
		providerErr.ContextUsedTokens, _ = strconv.Atoi(matches[1])
		providerErr.ContextMaxTokens, _ = strconv.Atoi(matches[2])
	}
}

func toProviderErrMessage(apiErr *openai.Error) string {
	if apiErr.Message != "" {
		return apiErr.Message
	}

	// For some OpenAI-compatible providers, the SDK is not always able to parse
	// the error message correctly.
	// Fallback to returning the raw response body in such cases.
	data, _ := io.ReadAll(apiErr.Response.Body)
	return string(data)
}

func toHeaderMap(in http.Header) (out map[string]string) {
	out = make(map[string]string, len(in)*2)
	for k, v := range in {
		if l := len(v); l > 0 {
			out[k] = v[l-1]
			out[strings.ToLower(k)] = v[l-1]
		}
	}
	return out
}
