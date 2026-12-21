// Package wirecheck holds the request-body checks in-repo conformance
// targets add through conformance.Target.CheckRequests: assertions that
// need to know a wire format, which the generic suite does not.
package wirecheck

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"testing"

	"charm.land/fantasy/v2/fantasytest/conformance"
)

// Default checks what every in-repo API puts on the wire: the output
// schema as json_schema (chat completions, Responses, Messages,
// Converse) or responseJsonSchema (generateContent).
func Default(t *testing.T, scenario string, bodies [][]byte) {
	if scenario == conformance.ScenarioStructuredOutput && !bytes.Contains(bodies[0], []byte(`"json_schema"`)) && !bytes.Contains(bodies[0], []byte(`"responseJsonSchema"`)) {
		t.Errorf("request lacks the output schema")
	}
}

// Anthropic adds Messages' explicit cache breakpoints to Default: every
// cache scenario request marks the last system and tool entries with
// cache_control.
func Anthropic(t *testing.T, scenario string, bodies [][]byte) {
	Default(t, scenario, bodies)
	if scenario != conformance.ScenarioCache {
		return
	}
	for i, b := range bodies {
		var w struct {
			System []struct {
				CacheControl jsontext.Value `json:"cache_control"`
			} `json:"system"`
			Tools []struct {
				CacheControl jsontext.Value `json:"cache_control"`
			} `json:"tools"`
		}
		if err := json.Unmarshal(b, &w); err != nil || len(w.System) == 0 || len(w.Tools) == 0 ||
			w.System[len(w.System)-1].CacheControl == nil || w.Tools[len(w.Tools)-1].CacheControl == nil {
			t.Errorf("request %d lacks cache_control on system and tools (%v)", i, err)
		}
	}
}
