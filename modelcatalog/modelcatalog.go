// Package modelcatalog maps a Charm Catwalk catalog onto fantasy's neutral
// request settings: it clamps a chosen reasoning effort to the levels a
// model advertises, turns a provider's declared request encoding into a
// transport compressor, and prices a call's usage.
//
// The api packages already know how to put fantasy.ReasoningConfig on their
// own wire; what a catalog adds is which levels a model takes, so a caller
// stops guessing from model names and stops sending settings the model
// rejects. Every function here answers from the catalog alone: no network,
// no provider quirks, no default catalog of its own.
//
// It is an optional package so a program that never imports it links no
// part of catwalk. Compression beyond gzip stays the caller's dependency:
// SetCompress takes brotli or dictionary compressors from the caller
// instead of importing transport/brotli.
package modelcatalog

import (
	"cmp"
	"slices"

	"charm.land/catwalk/v3/pkg/catwalk"
	"charm.land/fantasy/v2"
)

// level ranks a catalog effort value (catwalk.EffortLevel.Value) on
// fantasy's scale, whose seven names are the catalog's own. A value that
// names none reports false, the empty one included: EffortAuto means
// "whatever this model defaults to", not a level.
func level(value string) (fantasy.Effort, bool) {
	var e fantasy.Effort
	err := e.UnmarshalText([]byte(value))
	return e, err == nil && e != fantasy.EffortAuto
}

// canThink reports whether the catalog says the model takes a thinking
// parameter: it is toggleable, or always thinks and lists levels to choose
// between. Never, unset, and a mode this version does not know are guesses
// an upstream may reject, so Effort and Reasoning both refuse them; an
// always-thinking model with no levels has nothing to choose either.
func canThink(m catwalk.Model) bool {
	switch m.Reasoning.Thinking {
	case catwalk.ThinkingToggleable:
		return true
	case catwalk.ThinkingAlways:
		return len(m.Reasoning.EffortLevels) > 0
	}
	return false
}

// Effort clamps want to the levels this model advertises. The bool is
// false when the model cannot reason at all, so a caller stops setting
// the field instead of sending one upstream rejects. Levels the model
// lists but this version cannot name come back unchanged with false.
//
// A model that lists no levels is left to the api package: want comes back
// unchanged with true, because the catalog says nothing to clamp to.
// EffortAuto asks for the model's own default.
//
// A toggleable model can always turn thinking off, so EffortNone succeeds
// whether or not "none" is among its levels. A model that always thinks
// and lists no "none" returns its lowest level with false: the level is
// the nearest thing to off, and false says the ask was refused.
//
// Any other ask is never clamped down to EffortNone: a want below every
// real level gets the lowest of those. A model listing only "none" has
// none to give, and reports want with false. A thinking mode this version
// does not know comes back unchanged with false, as does a model that
// cannot reason.
func Effort(m catwalk.Model, want fantasy.Effort) (fantasy.Effort, bool) {
	if !canThink(m) {
		if m.Reasoning.Thinking == catwalk.ThinkingAlways {
			return fantasy.EffortAuto, false // no levels to choose
		}
		return want, false
	}
	// Turning thinking off is what toggleable means; the levels only say
	// how hard it can think when on.
	if want == fantasy.EffortNone && m.Reasoning.Thinking == catwalk.ThinkingToggleable {
		return want, true
	}
	levels := m.Reasoning.EffortLevels
	if len(levels) == 0 {
		return want, true
	}
	// The model's own default needs no scan: a level this version cannot
	// name is no reason to refuse it.
	if want == fantasy.EffortAuto {
		return DefaultEffort(m)
	}
	// Only a want of EffortNone may land on EffortNone: for any other,
	// clamping to it would silently turn thinking off. lo is the lowest
	// remaining level; pick the highest at or below want, which is want
	// itself when the model lists it.
	var lo, pick fantasy.Effort
	var haveLo, havePick, listsNone bool
	for _, l := range levels {
		e, ok := level(l.Value)
		if !ok {
			// An unnamed level could sit anywhere on the scale, so
			// clamping past it would be a guess. Say so instead.
			return want, false
		}
		if e == fantasy.EffortNone {
			listsNone = true
			if want != fantasy.EffortNone {
				continue
			}
		}
		if !haveLo || e < lo {
			lo, haveLo = e, true
		}
		if e <= want && (!havePick || e > pick) {
			pick, havePick = e, true
		}
	}
	if want == fantasy.EffortNone {
		if listsNone {
			return fantasy.EffortNone, true
		}
		return lo, false
	}
	if havePick {
		return pick, true
	}
	if !haveLo {
		return want, false // "none" is the only level
	}
	// want is below every level offered: the lowest one is the closest
	// the model can do, and it is still a level the model takes.
	return lo, true
}

// DefaultEffort is the model's own default, or its first level other than
// "none": lists such as none, low, high start at off, which a model only
// defaults to by declaring it. A default the model does not list, or a name
// this version cannot rank, is ignored in favour of that level; a model
// with no levels to name reports false.
func DefaultEffort(m catwalk.Model) (fantasy.Effort, bool) {
	levels := m.Reasoning.EffortLevels
	if !m.CanReason() || len(levels) == 0 {
		return fantasy.EffortAuto, false
	}
	if def := m.Reasoning.DefaultEffortLevel; def != "" {
		if e, ok := level(def); ok && slices.ContainsFunc(levels, func(l catwalk.EffortLevel) bool { return l.Value == def }) {
			return e, true
		}
	}
	first := levels[0]
	if i := slices.IndexFunc(levels, func(l catwalk.EffortLevel) bool { return l.Value != "none" }); i >= 0 {
		first = levels[i]
	}
	e, ok := level(first.Value)
	return e, ok
}

// Reasoning builds a config from a model's thinking capability. ok is
// false when thinking is never, unset, or an unknown mode: sending a
// thinking parameter for those is a guess an upstream may reject.
//
// A model that always thinks reports false when it lists no levels, since
// there is then nothing to choose. Some published models are marked
// always-thinking yet list levels, and Effort clamps a choice to them, so
// those report true with their default level: the two functions must agree
// or the caller never reaches the clamp.
//
// A toggleable model reports true even with no effort levels: turning
// thinking on is exactly what the field is for, and EffortAuto leaves
// the level to the api package.
func Reasoning(m catwalk.Model) (fantasy.ReasoningConfig, bool) {
	if !canThink(m) {
		return fantasy.ReasoningConfig{}, false
	}
	// DefaultEffort reports EffortAuto when there is no level to name.
	e, _ := DefaultEffort(m)
	return fantasy.ReasoningConfig{Effort: e}, true
}

// Cost prices u at the catalog's rates for m, in US dollars. Every token is
// billed once: cache reads and writes, which Usage.InputTokens includes, at
// their own rates and the rest of the input at the input rate. Reasoning
// tokens are part of the output.
//
// A negative token count, which only a broken upstream reports, is counted as
// zero, so it never lowers the cost.
//
// The catalog leaves a cache rate at zero when the provider does not price
// that kind separately, so those tokens cost what ordinary input does. A
// model with no prices at all costs 0. This is an estimate from list
// prices; when the API reports what it charged, Usage.CostUSD is the truth.
func Cost(m catwalk.Model, u fantasy.Usage) float64 {
	p := m.Pricing
	// Clamped first: a negative cache count would also inflate the fresh input.
	u.InputTokens, u.OutputTokens = max(u.InputTokens, 0), max(u.OutputTokens, 0)
	u.CacheReadTokens, u.CacheWriteTokens = max(u.CacheReadTokens, 0), max(u.CacheWriteTokens, 0)
	return (float64(u.FreshInputTokens())*p.Input +
		float64(u.CacheReadTokens)*cmp.Or(p.CacheHit, p.Input) +
		float64(u.CacheWriteTokens)*cmp.Or(p.CacheCreate, p.Input) +
		float64(u.OutputTokens)*p.Output) / 1e6
}
