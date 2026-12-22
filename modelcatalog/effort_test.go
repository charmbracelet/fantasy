package modelcatalog

import (
	"testing"

	"charm.land/catwalk/v3/pkg/catwalk"
	"charm.land/fantasy/v2"
)

func model(thinking catwalk.Thinking, def string, levels ...string) catwalk.Model {
	return catwalk.Model{
		ID: "test-model",
		Reasoning: catwalk.Reasoning{
			Thinking:           thinking,
			EffortLevels:       catwalk.NewEffortLevels(levels...),
			DefaultEffortLevel: def,
		},
	}
}

func TestEffort(t *testing.T) {
	// Every want is a fantasy.Effort written out; every want result is the
	// level the catalog's own name maps to on fantasy's scale.
	for _, tc := range []struct {
		name   string
		m      catwalk.Model
		want   fantasy.Effort
		got    fantasy.Effort
		gotOK  bool
		reason string
	}{
		{name: "max clamps to highest offered", m: model(catwalk.ThinkingToggleable, "medium", "low", "medium", "high"),
			want: fantasy.EffortMax, got: fantasy.EffortHigh, gotOK: true},
		{name: "xhigh clamps to high", m: model(catwalk.ThinkingToggleable, "", "low", "medium", "high"),
			want: fantasy.EffortXHigh, got: fantasy.EffortHigh, gotOK: true},
		{name: "listed level passes through", m: model(catwalk.ThinkingToggleable, "", "low", "medium", "high"),
			want: fantasy.EffortMedium, got: fantasy.EffortMedium, gotOK: true},
		{name: "below the lowest clamps up", m: model(catwalk.ThinkingToggleable, "", "low", "medium", "high"),
			want: fantasy.EffortMinimal, got: fantasy.EffortLow, gotOK: true,
			reason: "a clamp, not a refusal: low is a level the model takes"},
		{name: "none on a model that lists none", m: model(catwalk.ThinkingToggleable, "medium", "none", "low", "medium", "high"),
			want: fantasy.EffortNone, got: fantasy.EffortNone, gotOK: true},
		{name: "none on a model that cannot turn thinking off", m: model(catwalk.ThinkingAlways, "medium", "low", "medium", "high"),
			want: fantasy.EffortNone, got: fantasy.EffortLow, gotOK: false,
			reason: "ok false says the ask to turn thinking off was refused; low is the nearest level"},
		{name: "a toggleable model turns off without listing none", m: model(catwalk.ThinkingToggleable, "medium", "low", "medium", "high"),
			want: fantasy.EffortNone, got: fantasy.EffortNone, gotOK: true},
		{name: "a toggleable model turns off past an unnamed level", m: model(catwalk.ThinkingToggleable, "", "low", "ultra"),
			want: fantasy.EffortNone, got: fantasy.EffortNone, gotOK: true},
		{name: "low never clamps down to none", m: model(catwalk.ThinkingToggleable, "", "none", "high"),
			want: fantasy.EffortLow, got: fantasy.EffortHigh, gotOK: true},
		{name: "medium never clamps down to none", m: model(catwalk.ThinkingToggleable, "", "none", "high"),
			want: fantasy.EffortMedium, got: fantasy.EffortHigh, gotOK: true},
		{name: "medium never clamps down to none on an always model", m: model(catwalk.ThinkingAlways, "", "none", "high"),
			want: fantasy.EffortMedium, got: fantasy.EffortHigh, gotOK: true},
		{name: "none is the only level listed", m: model(catwalk.ThinkingToggleable, "", "none"),
			want: fantasy.EffortHigh, got: fantasy.EffortHigh, gotOK: false,
			reason: "there is no level to think at, and none would be the opposite of the ask"},
		{name: "default asks for the model default", m: model(catwalk.ThinkingToggleable, "medium", "low", "medium", "high"),
			want: fantasy.EffortAuto, got: fantasy.EffortMedium, gotOK: true},
		{name: "default without a declared default takes the first level", m: model(catwalk.ThinkingToggleable, "", "low", "medium", "high"),
			want: fantasy.EffortAuto, got: fantasy.EffortLow, gotOK: true},
		{name: "no levels leaves the choice to the api package", m: model(catwalk.ThinkingToggleable, ""),
			want: fantasy.EffortMax, got: fantasy.EffortMax, gotOK: true},
		{name: "no levels, default", m: model(catwalk.ThinkingToggleable, ""),
			want: fantasy.EffortAuto, got: fantasy.EffortAuto, gotOK: true},
		{name: "always thinks without levels takes none", m: model(catwalk.ThinkingAlways, ""),
			want: fantasy.EffortMax, got: fantasy.EffortAuto, gotOK: false,
			reason: "nothing to set on a model that thinks anyway; Reasoning says the same"},
		{name: "always thinks but lists levels: the ask is clamped to them", m: model(catwalk.ThinkingAlways, "high", "low", "high"),
			want: fantasy.EffortMax, got: fantasy.EffortHigh, gotOK: true},
		{name: "always thinks with levels: a listed level is taken as asked", m: model(catwalk.ThinkingAlways, "high", "low", "high"),
			want: fantasy.EffortLow, got: fantasy.EffortLow, gotOK: true},
		{name: "never thinks", m: model(catwalk.ThinkingNever, "high", "low", "high"),
			want: fantasy.EffortHigh, got: fantasy.EffortHigh, gotOK: false,
			reason: "ok false: the caller stops setting the field"},
		{name: "unset thinking cannot reason", m: model("", "", "low", "high"),
			want: fantasy.EffortHigh, got: fantasy.EffortHigh, gotOK: false},
		{name: "unnamed level in the list bails out", m: model(catwalk.ThinkingToggleable, "", "low", "ultra", "high"),
			want: fantasy.EffortMax, got: fantasy.EffortMax, gotOK: false,
			reason: "an unnamed level could sit between the ones we know; where to clamp would be a guess"},
		{name: "unnamed default falls back to the first level", m: model(catwalk.ThinkingToggleable, "turbo", "low", "high"),
			want: fantasy.EffortAuto, got: fantasy.EffortLow, gotOK: true},
		{name: "listed max is reachable", m: model(catwalk.ThinkingToggleable, "high", "low", "high", "max"),
			want: fantasy.EffortMax, got: fantasy.EffortMax, gotOK: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := Effort(tc.m, tc.want)
			if got != tc.got || ok != tc.gotOK {
				t.Fatalf("Effort(%d) = %d, %v; want %d, %v (%s)", tc.want, got, ok, tc.got, tc.gotOK, tc.reason)
			}
		})
	}
}

func TestReasoning(t *testing.T) {
	for _, tc := range []struct {
		name  string
		m     catwalk.Model
		got   fantasy.ReasoningConfig
		gotOK bool
	}{
		{name: "never", m: model(catwalk.ThinkingNever, "", "low", "high"), got: fantasy.ReasoningConfig{}, gotOK: false},
		{name: "unset", m: model("", ""), got: fantasy.ReasoningConfig{}, gotOK: false},
		{name: "always", m: model(catwalk.ThinkingAlways, ""), got: fantasy.ReasoningConfig{Effort: fantasy.EffortAuto}, gotOK: false},
		{name: "always with levels reports its default so the clamp is reached", m: model(catwalk.ThinkingAlways, "high", "low", "medium", "high"),
			got: fantasy.ReasoningConfig{Effort: fantasy.EffortHigh}, gotOK: true},
		{name: "always with an unlisted default falls back to the first level", m: model(catwalk.ThinkingAlways, "max", "low", "high"),
			got: fantasy.ReasoningConfig{Effort: fantasy.EffortLow}, gotOK: true},
		{name: "toggleable with a default", m: model(catwalk.ThinkingToggleable, "medium", "low", "medium", "high"),
			got: fantasy.ReasoningConfig{Effort: fantasy.EffortMedium}, gotOK: true},
		{name: "toggleable without levels", m: model(catwalk.ThinkingToggleable, ""),
			got: fantasy.ReasoningConfig{Effort: fantasy.EffortAuto}, gotOK: true},
		{name: "toggleable with only unnamed levels", m: model(catwalk.ThinkingToggleable, "", "ultra"),
			got: fantasy.ReasoningConfig{Effort: fantasy.EffortAuto}, gotOK: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := Reasoning(tc.m)
			if got != tc.got || ok != tc.gotOK {
				t.Fatalf("Reasoning() = %+v, %v; want %+v, %v", got, ok, tc.got, tc.gotOK)
			}
		})
	}
}

func TestDefaultEffort(t *testing.T) {
	for _, tc := range []struct {
		name  string
		m     catwalk.Model
		got   fantasy.Effort
		gotOK bool
	}{
		{name: "declared default", m: model(catwalk.ThinkingToggleable, "high", "low", "medium", "high"),
			got: fantasy.EffortHigh, gotOK: true},
		{name: "first level when no default", m: model(catwalk.ThinkingToggleable, "", "low", "high"),
			got: fantasy.EffortLow, gotOK: true},
		{name: "first level when default is not listed", m: model(catwalk.ThinkingToggleable, "max", "low", "high"),
			got: fantasy.EffortLow, gotOK: true},
		{name: "first level when default is unnameable", m: model(catwalk.ThinkingToggleable, "turbo", "medium", "high"),
			got: fantasy.EffortMedium, gotOK: true},
		{name: "no default does not turn thinking off", m: model(catwalk.ThinkingToggleable, "", "none", "low", "high"),
			got: fantasy.EffortLow, gotOK: true},
		{name: "no default on an always model", m: model(catwalk.ThinkingAlways, "", "none", "low", "high"),
			got: fantasy.EffortLow, gotOK: true},
		{name: "declared default of none", m: model(catwalk.ThinkingToggleable, "none", "none", "low", "high"),
			got: fantasy.EffortNone, gotOK: true},
		{name: "ignored default does not turn thinking off", m: model(catwalk.ThinkingToggleable, "turbo", "none", "low"),
			got: fantasy.EffortLow, gotOK: true},
		{name: "none is the only level", m: model(catwalk.ThinkingToggleable, "", "none"),
			got: fantasy.EffortNone, gotOK: true},
		{name: "unnamed first level", m: model(catwalk.ThinkingToggleable, "", "ultra", "high"),
			got: fantasy.EffortAuto, gotOK: false},
		{name: "no levels", m: model(catwalk.ThinkingToggleable, "high"),
			got: fantasy.EffortAuto, gotOK: false},
		{name: "never thinks", m: model(catwalk.ThinkingNever, "high", "low", "high"),
			got: fantasy.EffortAuto, gotOK: false},
		{name: "unset thinking", m: model("", "high", "low", "high"),
			got: fantasy.EffortAuto, gotOK: false},
		{name: "always thinks with levels", m: model(catwalk.ThinkingAlways, "low", "low", "high"),
			got: fantasy.EffortLow, gotOK: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := DefaultEffort(tc.m)
			if got != tc.got || ok != tc.gotOK {
				t.Fatalf("DefaultEffort() = %d, %v; want %d, %v", got, ok, tc.got, tc.gotOK)
			}
		})
	}
}
