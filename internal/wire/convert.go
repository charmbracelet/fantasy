package wire

import (
	"encoding/base64"
	"time"

	"charm.land/fantasy/v2"
)

// MinThinkingBudget is the smallest budget_tokens the Anthropic APIs
// accept, on Messages and on Converse's Claude models.
const MinThinkingBudget = 1024

// Invalid reports a fantasy.Request the API cannot express; param names
// the wire member at fault.
//
//go:noinline // error construction is not hot; inlining it at every site costs KiB
func Invalid(api, param, msg string) *fantasy.Error {
	return &fantasy.Error{Kind: fantasy.ErrInvalidRequest, API: api, Param: param, Message: msg}
}

// Options returns the request's own option value, else defaults, else a
// zero value of the same type. A request's own options replace the
// client's whole, not field by field.
func Options[E any, T interface {
	*E
	fantasy.Option
}](r *fantasy.Request, defaults T) T {
	if o, ok := fantasy.OptionFor[T](r); ok {
		return o
	}
	if defaults != nil {
		return defaults
	}
	return new(E)
}

// CheckReasoning refuses thinking that is turned off and given a budget:
// each API would settle the contradiction its own way.
func CheckReasoning(api string, r *fantasy.Request) error {
	if rc := r.Reasoning; rc != nil && rc.Effort == fantasy.EffortNone && rc.Budget != 0 {
		return Invalid(api, "reasoning", "Reasoning has a Budget with EffortNone")
	}
	return nil
}

// OpenAIEffort maps a fantasy.Effort to reasoning_effort on the OpenAI
// scale, which tops out at xhigh; EffortAuto sends nothing.
func OpenAIEffort(e fantasy.Effort) string {
	switch e {
	case fantasy.EffortNone:
		return "none"
	case fantasy.EffortMinimal:
		return "minimal"
	case fantasy.EffortLow:
		return "low"
	case fantasy.EffortMedium:
		return "medium"
	case fantasy.EffortHigh:
		return "high"
	case fantasy.EffortXHigh, fantasy.EffortMax:
		return "xhigh" // the top of OpenAI's scale
	}
	return ""
}

// AnthropicBudget maps a fantasy.Effort to Claude thinking tokens, on
// Messages and on Converse's Claude models. EffortAuto means the caller
// asked for reasoning without a level.
func AnthropicBudget(e fantasy.Effort) int {
	switch e {
	case fantasy.EffortMinimal:
		return MinThinkingBudget
	case fantasy.EffortLow:
		return 2048
	case fantasy.EffortHigh:
		return 16384
	case fantasy.EffortXHigh:
		return 24576
	case fantasy.EffortMax:
		return 32768
	}
	return 8192 // EffortAuto, EffortMedium
}

// CacheTTL is the ttl member Anthropic's cache_control and Converse's
// cachePoint send for a hint: "" for no hint or no TTL (the API's default
// five minutes), "5m" up to five minutes, and "1h" beyond. A ten-minute
// hint asks for the hour: it must not fall back to the default.
func CacheTTL(h *fantasy.CacheHint) string {
	switch {
	case h == nil || h.TTL == 0:
		return ""
	case h.TTL <= 5*time.Minute:
		return "5m"
	}
	return "1h"
}

// DataURI is mt's data as a data: URL, the one way the OpenAI-shaped APIs
// carry inline file bytes.
func DataURI(mt string, data []byte) string {
	prefix := "data:" + mt + ";base64,"
	b := make([]byte, len(prefix)+base64.StdEncoding.EncodedLen(len(data)))
	copy(b, prefix)
	base64.StdEncoding.Encode(b[len(prefix):], data)
	return string(b)
}
