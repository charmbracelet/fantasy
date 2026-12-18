package generatecontent

import (
	"strings"

	"charm.land/fantasy/v2"
)

// family is a Gemini model line with its own thinking controls.
type family uint8

const (
	familyUnknown family = iota
	family25Pro
	family25Flash
	family25FlashLite
	family3Pro
	family3Flash
	family3FlashLite
)

// Thinking levels, as bits of levelSet.
const (
	levelMinimal = 1 << iota
	levelLow
	levelMedium
	levelHigh
)

var levelNames = [...]string{"MINIMAL", "LOW", "MEDIUM", "HIGH"}

// caps are what a family's thinkingConfig accepts: a budget range for
// Gemini 2.5, levels for Gemini 3 and later.
type caps struct {
	min, max int  // budget range when thinking is on
	off      bool // budget 0 turns thinking off
	levels   uint8
}

// capsOf is the capability table, from the Gemini thinking docs.
func capsOf(f family) caps {
	switch f {
	case family25Pro:
		return caps{min: 128, max: 32768}
	case family25Flash:
		return caps{min: 1, max: 24576, off: true}
	case family25FlashLite:
		return caps{min: 512, max: 24576, off: true}
	case family3Pro:
		return caps{levels: levelLow | levelHigh}
	case family3Flash, family3FlashLite:
		return caps{levels: levelMinimal | levelLow | levelMedium | levelHigh}
	}
	return caps{}
}

// Generation is the major version in a gemini-N model id (resource
// prefixes allowed), 0 if none; adapters gate wire quirks on it.
func Generation(model string) int { return generation(model) }

// generation is the major version in a gemini-N model id, 0 if none.
func generation(model string) int {
	m := baseModel(model)
	rest, ok := strings.CutPrefix(m, "gemini-")
	if !ok {
		return 0
	}
	n := 0
	for i := 0; i < len(rest) && rest[i] >= '0' && rest[i] <= '9'; i++ {
		n = n*10 + int(rest[i]-'0')
	}
	if n == 0 && strings.HasSuffix(m, "-latest") {
		return 3 // the unversioned -latest aliases point at the Gemini 3 line
	}
	return n
}

// baseModel drops a resource prefix (models/, publishers/google/models/).
func baseModel(m string) string {
	return strings.ToLower(m[strings.LastIndexByte(m, '/')+1:])
}

// familyOf reads the family from a model id.
func familyOf(model string) family {
	m := baseModel(model)
	g := generation(model)
	switch {
	case strings.HasPrefix(m, "gemini-2.5-pro"):
		return family25Pro
	case strings.HasPrefix(m, "gemini-2.5-flash-lite"):
		return family25FlashLite
	case strings.HasPrefix(m, "gemini-2.5-flash"):
		return family25Flash
	case g < 3:
		return familyUnknown
	case strings.Contains(m, "-pro"):
		return family3Pro
	case strings.Contains(m, "flash-lite"):
		return family3FlashLite
	case strings.Contains(m, "flash"):
		return family3Flash
	}
	return familyUnknown
}

// effortBudget maps an Effort to a Gemini 2.5 budget before clamping; -1
// asks for dynamic thinking.
func effortBudget(e fantasy.Effort) int {
	switch e {
	case fantasy.EffortMinimal:
		return 512
	case fantasy.EffortLow:
		return 2048
	case fantasy.EffortMedium:
		return 8192
	case fantasy.EffortHigh:
		return 16384
	case fantasy.EffortXHigh:
		return 24576
	case fantasy.EffortMax:
		return 32768
	}
	return -1
}

// effortLevel maps an Effort to the nearest level the family supports;
// ties go up. None is the lowest supported level: Gemini 3 cannot turn
// thinking off.
func effortLevel(e fantasy.Effort, set uint8) string {
	want := 0
	switch e {
	case fantasy.EffortLow:
		want = 1
	case fantasy.EffortMedium:
		want = 2
	case fantasy.EffortHigh, fantasy.EffortXHigh, fantasy.EffortMax:
		want = 3
	}
	best, dist := -1, 99
	for i := range levelNames {
		d := i - want
		if d < 0 {
			d = -d
		}
		if set&(1<<i) != 0 && (d < dist || d == dist && i > best) {
			best, dist = i, d
		}
	}
	if best < 0 {
		return ""
	}
	return levelNames[best]
}

// thinking sets thinkingConfig from Request.Reasoning, within what the
// model family accepts:
//
//   - Gemini 2.5: a budget from Budget or Effort, clamped to the family's
//     range; None turns thinking off where the model can (Flash, Flash
//     Lite) and is the minimum budget on Pro.
//   - Gemini 3 and later: Effort becomes the nearest supported level; a
//     Budget without an Effort is sent as thinkingBudget unclamped, which
//     these models still accept and map themselves.
//   - Unknown models (Gemma, Gemini 2.0, new lines): Effort sends nothing,
//     so a model without thinking is not broken; Budget passes through.
//
// Options.ThinkingLevel and ThinkingBudget are sent as given.
func thinking(g *GenerationConfig, r *fantasy.Request, opts *Options) error {
	if opts.ThinkingLevel != "" && opts.ThinkingBudget != nil {
		return invalid("thinkingConfig", "thinking level and budget are mutually exclusive")
	}
	rc := r.Reasoning
	t := &ThinkingConfig{ThinkingLevel: opts.ThinkingLevel, ThinkingBudget: opts.ThinkingBudget}
	if t.ThinkingLevel == "" && t.ThinkingBudget == nil {
		if rc == nil {
			return nil
		}
		f := familyOf(r.Model)
		c := capsOf(f)
		switch {
		case c.max > 0: // Gemini 2.5
			b := rc.Budget
			switch {
			case rc.Effort == fantasy.EffortNone && c.off:
				b = 0
			case rc.Effort == fantasy.EffortNone:
				b = c.min
			case b == 0:
				b = effortBudget(rc.Effort)
			}
			if b > 0 {
				b = max(c.min, min(b, c.max))
			}
			t.ThinkingBudget = &b
		case c.levels != 0 && rc.Effort != fantasy.EffortDefault:
			t.ThinkingLevel = effortLevel(rc.Effort, c.levels)
		case rc.Budget > 0:
			b := rc.Budget
			t.ThinkingBudget = &b
		case f == familyUnknown:
			return nil
		}
	}
	off := t.ThinkingBudget != nil && *t.ThinkingBudget == 0 || rc != nil && rc.Effort == fantasy.EffortNone
	t.IncludeThoughts = rc != nil && !off && !opts.HideThoughts
	g.ThinkingConfig = t
	return nil
}
