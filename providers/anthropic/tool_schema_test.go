package anthropic

import (
	"encoding/json"
	"testing"

	"charm.land/fantasy"
	"github.com/stretchr/testify/require"
)

// TestToTools_InputSchemaFromJSON checks that a function tool schema decoded
// from JSON (where "required" is []any) keeps its required list and every
// root keyword, not just "properties".
func TestToTools_InputSchemaFromJSON(t *testing.T) {
	t.Parallel()

	const schemaJSON = `{
		"type": "object",
		"description": "lookup input",
		"properties": {
			"location": {"$ref": "#/$defs/loc"},
			"units": {"type": "string"}
		},
		"required": ["location"],
		"additionalProperties": false,
		"$defs": {"loc": {"type": "string"}}
	}`
	var inputSchema map[string]any
	require.NoError(t, json.Unmarshal([]byte(schemaJSON), &inputSchema))

	lm := languageModel{options: options{}}
	tools := []fantasy.Tool{fantasy.FunctionTool{Name: "lookup", Description: "Look up", InputSchema: inputSchema}}

	rawTools, _, warnings, _ := lm.toTools(tools, nil, false)
	require.Empty(t, warnings)
	require.Len(t, rawTools, 1)

	var tool struct {
		InputSchema map[string]any `json:"input_schema"`
	}
	require.NoError(t, json.Unmarshal(rawTools[0], &tool))

	var want map[string]any
	require.NoError(t, json.Unmarshal([]byte(schemaJSON), &want))
	require.Equal(t, want, tool.InputSchema)

	// Tool definitions are part of Anthropic's cached prompt prefix, so the
	// encoding must be byte-stable across calls.
	for range 20 {
		again, _, _, _ := lm.toTools(tools, nil, false)
		require.Equal(t, string(rawTools[0]), string(again[0]))
	}
	// The caller's schema must not be mutated.
	require.Equal(t, want, inputSchema)
}

// TestToTools_InputSchemaUnchanged pins the encoding of schemas that only use
// type/properties/required so existing requests (and cassettes) keep their
// exact bytes; the first four cases are the legacy shapes.
func TestToTools_InputSchemaUnchanged(t *testing.T) {
	t.Parallel()

	props := map[string]any{"a": map[string]any{"type": "string"}}
	tests := []struct {
		name   string
		schema map[string]any
		want   string
	}{
		{"required", map[string]any{"type": "object", "properties": props, "required": []string{"a"}}, `{"properties":{"a":{"type":"string"}},"required":["a"],"type":"object"}`},
		{"nil required", map[string]any{"type": "object", "properties": props, "required": []string(nil)}, `{"properties":{"a":{"type":"string"}},"type":"object"}`},
		{"no required", map[string]any{"type": "object", "properties": props}, `{"properties":{"a":{"type":"string"}},"required":[],"type":"object"}`},
		{"empty", map[string]any{}, `{"required":[],"type":"object"}`},
		{"nil schema", nil, `{"required":[],"type":"object"}`},
		{"conflicting root type", map[string]any{"type": "array", "properties": props, "required": []any{"a"}}, `{"properties":{"a":{"type":"string"}},"required":["a"],"type":"object"}`},
		{"nil properties", map[string]any{"properties": nil, "required": []string{"a"}}, `{"required":["a"],"type":"object"}`},
		{"non-array required", map[string]any{"required": "a"}, `{"required":[],"type":"object"}`},
		{"malformed required kept", map[string]any{"required": []any{"a", 1}}, `{"required":["a",1],"type":"object"}`},
	}
	lm := languageModel{options: options{}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			raw, _, _, _ := lm.toTools([]fantasy.Tool{fantasy.FunctionTool{Name: "x", InputSchema: tt.schema}}, nil, false)
			require.Len(t, raw, 1)
			var tool struct {
				InputSchema json.RawMessage `json:"input_schema"`
			}
			require.NoError(t, json.Unmarshal(raw[0], &tool))
			require.Equal(t, tt.want, string(tool.InputSchema))
		})
	}
}
