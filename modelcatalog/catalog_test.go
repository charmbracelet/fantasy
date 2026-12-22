package modelcatalog

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"charm.land/catwalk/v3/pkg/catwalk"
	"charm.land/catwalk/v3/pkg/embedded"
	"charm.land/fantasy/v2"
)

// scale pins the catalog's level names to fantasy's ordered scale. It is
// written from fantasy.Effort's own declaration (Default, None, Minimal,
// Low, Medium, High, XHigh, Max) and from the values the published catalog
// uses, never from level(), so a rename on either side is loud.
var scale = [...]struct {
	name string
	e    fantasy.Effort
}{
	{"none", fantasy.EffortNone},
	{"minimal", fantasy.EffortMinimal},
	{"low", fantasy.EffortLow},
	{"medium", fantasy.EffortMedium},
	{"high", fantasy.EffortHigh},
	{"xhigh", fantasy.EffortXHigh},
	{"max", fantasy.EffortMax},
}

// rank is the independent reading of scale: the position of a name on
// fantasy's ladder, used to derive expectations for whole-catalog checks.
func rank(name string) (fantasy.Effort, bool) {
	for _, s := range scale {
		if s.name == name {
			return s.e, true
		}
	}
	return fantasy.EffortAuto, false
}

// TestLevelNames walks both sides: every fantasy.Effort against the name
// this package reads for it, and every effort_levels value in the embedded
// catalog against the names this package accepts. A catalog value it
// cannot name, or a name no published model uses, fails here.
func TestLevelNames(t *testing.T) {
	// The scale's order is fantasy's iota order, with Default first and
	// Max last; pin it so a new level inserted upstream cannot silently
	// reorder the clamp.
	for i, s := range scale {
		if want := fantasy.EffortAuto + fantasy.Effort(i+1); s.e != want {
			t.Errorf("scale[%d] %q = %d, want %d (fantasy.Effort order changed)", i, s.name, s.e, want)
		}
	}
	if fantasy.EffortMax != fantasy.EffortXHigh+1 {
		t.Errorf("EffortMax = %d, want XHigh+1 = %d", fantasy.EffortMax, fantasy.EffortXHigh+1)
	}
	for _, s := range scale {
		got, ok := level(s.name)
		if !ok || got != s.e {
			t.Errorf("level(%q) = %d, %v; want %d, true", s.name, got, ok, s.e)
		}
	}

	counts := map[string]int{}
	var models, withLevels int
	for _, p := range embedded.GetAll() {
		for _, m := range p.Models {
			models++
			if len(m.Reasoning.EffortLevels) > 0 {
				withLevels++
			}
			for _, l := range m.Reasoning.EffortLevels {
				counts[l.Value]++
				if _, ok := rank(l.Value); !ok {
					t.Errorf("catalog %s/%s lists effort level %q this package cannot name", p.ID, m.ID, l.Value)
					continue
				}
				if got, ok := level(l.Value); !ok || got != mustRank(t, l.Value) {
					t.Errorf("level(%q) = %d, %v; want %d, true (%s/%s)", l.Value, got, ok, mustRank(t, l.Value), p.ID, m.ID)
				}
			}
			if d := m.Reasoning.DefaultEffortLevel; d != "" {
				if _, ok := rank(d); !ok {
					t.Errorf("catalog %s/%s defaults to effort %q this package cannot name", p.ID, m.ID, d)
				}
			}
		}
	}
	for _, s := range scale {
		if counts[s.name] == 0 {
			t.Errorf("this package accepts effort level %q, which no published model uses", s.name)
		}
	}
	// Names a future catalog might use, or a caller might guess. Accepting
	// one no model publishes would be dead scale surface.
	for _, s := range []string{"", "max", "auto", "off", "on", "default", "none ", "x-high", "X-High", "XHIGH", "High", "LOW", "thinking", "enabled", "disabled", "budget", "ultra"} {
		if _, used := counts[s]; used {
			continue // the catalog does use it; the walk above already pinned it
		}
		if _, ok := level(s); ok {
			t.Errorf("this package accepts effort level %q, which no published model uses", s)
		}
	}
	t.Logf("embedded catalog: %d providers, %d models, %d with effort levels", len(embedded.GetAll()), models, withLevels)
	t.Logf("effort_levels values: %s", histogram(counts))
}

func mustRank(t *testing.T, name string) fantasy.Effort {
	t.Helper()
	e, ok := rank(name)
	if !ok {
		t.Fatalf("no independent rank for %q", name)
	}
	return e
}

func histogram(counts map[string]int) string {
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", k, counts[k]))
	}
	return strings.Join(parts, " ")
}

// TestCatalogReport counts what the published catalog actually declares, so
// the adapter's assumptions are visible in test output rather than folklore.
func TestCatalogReport(t *testing.T) {
	thinking, encodings, defaults, types := map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}
	var levelsButNever, alwaysWithLevels, noDefault, unlistedDefault int
	for _, p := range embedded.GetAll() {
		encodings[string(p.RequestEncoding)]++
		for _, m := range p.Models {
			thinking[string(m.Reasoning.Thinking)]++
			types[string(m.EffectiveType(p.Type))]++
			if len(m.Reasoning.EffortLevels) > 0 {
				switch m.Reasoning.Thinking {
				case catwalk.ThinkingNever, "":
					levelsButNever++
				case catwalk.ThinkingAlways:
					alwaysWithLevels++
				}
				if m.Reasoning.DefaultEffortLevel == "" {
					noDefault++
				} else if !slices.Contains(m.ReasoningEffortLevels(), m.Reasoning.DefaultEffortLevel) {
					unlistedDefault++
				}
			}
			if d := m.Reasoning.DefaultEffortLevel; d != "" {
				defaults[d]++
			}
		}
	}
	t.Logf("thinking: %s", histogram(thinking))
	t.Logf("request_encoding (per provider): %s", histogram(encodings))
	t.Logf("default_effort_level: %s", histogram(defaults))
	t.Logf("effective type: %s", histogram(types))
	t.Logf("models with levels but thinking never/unset: %d; always with levels: %d; levels without a default: %d; default not in levels: %d",
		levelsButNever, alwaysWithLevels, noDefault, unlistedDefault)
}

// TestCatalogClamp checks the clamp against every published model, with the
// expected level derived from scale rather than from Effort: the highest
// level a model lists is what Max must land on. None always succeeds on a
// toggleable model; one that always thinks falls back to its lowest level.
func TestCatalogClamp(t *testing.T) {
	for _, p := range embedded.GetAll() {
		for _, m := range p.Models {
			levels := m.ReasoningEffortLevels()
			// A model that always thinks takes a level when it lists any,
			// like a toggleable one, so the general rules below cover it.
			// One that lists none takes none, and Reasoning says the same.
			if m.Reasoning.Thinking == catwalk.ThinkingAlways && len(levels) == 0 {
				if got, ok := Effort(m, fantasy.EffortMax); got != fantasy.EffortAuto || ok {
					t.Errorf("%s/%s always thinks without levels: Effort(Max) = %d, %v; want Default, false", p.ID, m.ID, got, ok)
				}
				continue
			}
			if !m.CanReason() {
				if got, ok := Effort(m, fantasy.EffortMax); got != fantasy.EffortMax || ok {
					t.Errorf("%s/%s cannot reason: Effort(Max) = %d, %v; want Max, false", p.ID, m.ID, got, ok)
				}
				continue
			}
			if len(levels) == 0 {
				if got, ok := Effort(m, fantasy.EffortMax); got != fantasy.EffortMax || !ok {
					t.Errorf("%s/%s: no levels: Effort(Max) = %d, %v; want Max, true", p.ID, m.ID, got, ok)
				}
				continue
			}
			hi, lo := fantasy.EffortAuto, fantasy.EffortMax
			for _, name := range levels {
				e := mustRank(t, name)
				hi, lo = max(hi, e), min(lo, e)
			}
			if got, ok := Effort(m, fantasy.EffortMax); got != hi || !ok {
				t.Errorf("%s/%s %v: Effort(Max) = %d, %v; want %d, true", p.ID, m.ID, levels, got, ok, hi)
			}
			wantNone, wantOK := lo, lo == fantasy.EffortNone
			if m.Reasoning.Thinking == catwalk.ThinkingToggleable {
				wantNone, wantOK = fantasy.EffortNone, true
			}
			if got, ok := Effort(m, fantasy.EffortNone); got != wantNone || ok != wantOK {
				t.Errorf("%s/%s %v: Effort(None) = %d, %v; want %d, %v", p.ID, m.ID, levels, got, ok, wantNone, wantOK)
			}
			if got, ok := Effort(m, fantasy.EffortAuto); got != catalogDefault(t, m) || !ok {
				t.Errorf("%s/%s %v: Effort(Default) = %d, %v; want %d, true", p.ID, m.ID, levels, got, ok, catalogDefault(t, m))
			}
			// Every level the model lists is reachable unchanged.
			for _, name := range levels {
				e := mustRank(t, name)
				if got, ok := Effort(m, e); got != e || !ok {
					t.Errorf("%s/%s: Effort(%d for %q) = %d, %v; want %d, true", p.ID, m.ID, e, name, got, ok, e)
				}
			}
		}
	}
}

// catalogDefault reads a model's default off the catalog by hand: the
// declared default when the model lists it, else its first level, else
// EffortAuto for a model with no levels at all.
func catalogDefault(t *testing.T, m catwalk.Model) fantasy.Effort {
	t.Helper()
	levels := m.ReasoningEffortLevels()
	if len(levels) == 0 {
		return fantasy.EffortAuto
	}
	if d := m.Reasoning.DefaultEffortLevel; d != "" && slices.Contains(levels, d) {
		return mustRank(t, d)
	}
	return mustRank(t, levels[0])
}
