package fantasy

// Usage counts tokens. InputTokens includes cached tokens, so
// InputTokens - CacheReadTokens - CacheWriteTokens were processed fresh.
// OutputTokens includes ReasoningTokens. Zero means not reported.
type Usage struct {
	InputTokens      int64 `json:"input_tokens,omitzero"`
	CacheReadTokens  int64 `json:"cache_read_tokens,omitzero"`
	CacheWriteTokens int64 `json:"cache_write_tokens,omitzero"`
	OutputTokens     int64 `json:"output_tokens,omitzero"`
	ReasoningTokens  int64 `json:"reasoning_tokens,omitzero"`
	// CostUSD is what the API says the call cost (OpenRouter, Vercel);
	// fantasy never prices usage itself.
	CostUSD float64 `json:"cost_usd,omitzero"`
}

// Add returns the sum of u and v, for totals across steps.
func (u Usage) Add(v Usage) Usage {
	return Usage{
		InputTokens:      u.InputTokens + v.InputTokens,
		CacheReadTokens:  u.CacheReadTokens + v.CacheReadTokens,
		CacheWriteTokens: u.CacheWriteTokens + v.CacheWriteTokens,
		OutputTokens:     u.OutputTokens + v.OutputTokens,
		ReasoningTokens:  u.ReasoningTokens + v.ReasoningTokens,
		CostUSD:          u.CostUSD + v.CostUSD,
	}
}

// Merge overlays the reported (non-zero) fields of v onto u. Streams report
// usage piecemeal, and a later chunk without a field must not erase it.
func (u Usage) Merge(v Usage) Usage {
	set := func(dst *int64, src int64) {
		if src != 0 {
			*dst = src
		}
	}
	set(&u.InputTokens, v.InputTokens)
	set(&u.CacheReadTokens, v.CacheReadTokens)
	set(&u.CacheWriteTokens, v.CacheWriteTokens)
	set(&u.OutputTokens, v.OutputTokens)
	set(&u.ReasoningTokens, v.ReasoningTokens)
	if v.CostUSD != 0 {
		u.CostUSD = v.CostUSD
	}
	return u
}
