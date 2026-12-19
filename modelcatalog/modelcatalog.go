// Package modelcatalog maps a Charm Catwalk catalog onto fantasy's neutral
// request settings: it clamps a chosen reasoning effort to the levels a
// model advertises, and turns a provider's declared request encoding into
// a transport compressor.
//
// The api packages already know how to put fantasy.ReasoningConfig on their
// own wire; what a catalog adds is which levels a model takes, so a caller
// stops guessing from model names and stops sending settings the model
// rejects. Every function here answers from the catalog alone: no network,
// no provider quirks, no default catalog of its own.
//
// This is a separate module so a program that never reads a catalog links
// no part of catwalk. Compression beyond gzip stays the caller's
// dependency: SetCompress takes brotli or dictionary compressors from the
// caller instead of importing transport/brotli.
package modelcatalog

import (
	"slices"

	"charm.land/catwalk/v3/pkg/catwalk"
	"charm.land/fantasy/v2"
)

// level ranks a catalog effort value on fantasy's scale. The names are the
// catalog's own (catwalk.EffortLevel.Value); the seven it publishes are
// exactly fantasy's seven named levels, "max" included, so a model that
// advertises a top level of its own keeps it. EffortDefault is the only
// level with no name: it means "whatever this model defaults to".
func level(value string) (fantasy.Effort, bool) {
	switch value {
	case "none":
		return fantasy.EffortNone, true
	case "minimal":
		return fantasy.EffortMinimal, true
	case "low":
		return fantasy.EffortLow, true
	case "medium":
		return fantasy.EffortMedium, true
	case "high":
		return fantasy.EffortHigh, true
	case "xhigh":
		return fantasy.EffortXHigh, true
	case "max":
		return fantasy.EffortMax, true
	}
	return fantasy.EffortDefault, false
}

// Effort clamps want to the levels this model advertises. The bool is
// false when the model cannot reason at all, so a caller stops setting
// the field instead of sending one upstream rejects. Levels the model
// lists but this version cannot name come back unchanged with false.
//
// A model that lists no levels is left to the api package: want comes back
// unchanged with true, because the catalog says nothing to clamp to.
// EffortDefault asks for the model's own default. EffortNone on a model
// that cannot turn thinking off returns its lowest level with false: the
// level is the nearest thing to off, and false says the ask was refused.
// A thinking mode this version does not know comes back unchanged with
// false, as does a model that cannot reason.
func Effort(m catwalk.Model, want fantasy.Effort) (fantasy.Effort, bool) {
	switch m.Reasoning.Thinking {
	case "", catwalk.ThinkingNever:
		return want, false
	case catwalk.ThinkingAlways:
		// A model that always thinks but still lists levels takes a
		// level, so the user's ask is clamped to them like any other. One
		// that lists none takes none, and Reasoning says the same.
		if len(m.Reasoning.EffortLevels) == 0 {
			return fantasy.EffortDefault, false
		}
	case catwalk.ThinkingToggleable:
	default:
		// A thinking mode this version does not know. Refusing is the
		// same stance as an unnameable level: the api package decides.
		return want, false
	}
	levels := m.Reasoning.EffortLevels
	if len(levels) == 0 {
		return want, true
	}
	// lo is the nearest level to off; pick the highest level at or below
	// want, which is want itself when the model lists it.
	var lo, pick fantasy.Effort
	var havePick bool
	for i, l := range levels {
		e, ok := level(l.Value)
		if !ok {
			// An unnamed level could sit anywhere on the scale, so
			// clamping past it would be a guess. Say so instead.
			return want, false
		}
		if i == 0 || e < lo {
			lo = e
		}
		if e <= want && (!havePick || e > pick) {
			pick, havePick = e, true
		}
	}
	switch want {
	case fantasy.EffortDefault:
		return DefaultEffort(m)
	case fantasy.EffortNone:
		if lo == fantasy.EffortNone {
			return fantasy.EffortNone, true
		}
		return lo, false
	}
	if havePick {
		return pick, true
	}
	// want is below every level offered: the lowest one is the closest
	// the model can do, and it is still a level the model takes.
	return lo, true
}

// DefaultEffort is the model's own default, or its first level. A default
// the model does not list, or a name this version cannot rank, is ignored
// in favour of the first level; a model with no levels to name reports
// false.
func DefaultEffort(m catwalk.Model) (fantasy.Effort, bool) {
	levels := m.Reasoning.EffortLevels
	if !m.CanReason() || len(levels) == 0 {
		return fantasy.EffortDefault, false
	}
	if def := m.Reasoning.DefaultEffortLevel; def != "" {
		if e, ok := level(def); ok && slices.ContainsFunc(levels, func(l catwalk.EffortLevel) bool { return l.Value == def }) {
			return e, true
		}
	}
	e, ok := level(levels[0].Value)
	return e, ok
}

// Reasoning builds a config from a model's thinking capability. ok is
// false when thinking is never, unset, or an unknown mode: sending a
// thinking parameter for those is a guess an upstream may reject.
//
// A model that always thinks reports false when it lists no levels, since
// there is then nothing to choose. Fourteen published models are marked
// always-thinking yet list levels, and Effort clamps a choice to them, so
// those report true with their default level: the two functions must agree
// or the caller never reaches the clamp.
//
// A toggleable model reports true even with no effort levels: turning
// thinking on is exactly what the field is for, and EffortDefault leaves
// the level to the api package.
func Reasoning(m catwalk.Model) (fantasy.ReasoningConfig, bool) {
	switch m.Reasoning.Thinking {
	case "", catwalk.ThinkingNever:
		return fantasy.ReasoningConfig{}, false
	case catwalk.ThinkingAlways:
		if len(m.Reasoning.EffortLevels) == 0 {
			return fantasy.ReasoningConfig{Effort: fantasy.EffortDefault}, false
		}
	case catwalk.ThinkingToggleable:
	default:
		// A thinking mode this version does not know: sending a thinking
		// parameter for it would be a guess.
		return fantasy.ReasoningConfig{}, false
	}
	e, ok := DefaultEffort(m)
	if !ok {
		e = fantasy.EffortDefault
	}
	return fantasy.ReasoningConfig{Effort: e}, true
}
