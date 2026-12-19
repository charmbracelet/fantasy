package fantasy

import (
	"reflect"
	"testing"
)

func TestToolDefinitionPreservesNativeSchemaAndOptions(t *testing.T) {
	tool := &mockTool{
		providerOptions: ProviderOptions{"test": &mockProviderData{Key: "preserve"}},
		name:            "lookup", description: "Find a saved record.",
		parameters: map[string]any{"id": map[string]any{"type": "string"}}, required: []string{"id"},
	}
	definition := ToolDefinition(tool)
	if definition.Name != "lookup" || definition.Description != tool.description ||
		!reflect.DeepEqual(definition.InputSchema["properties"], tool.parameters) ||
		!reflect.DeepEqual(definition.InputSchema["required"], tool.required) ||
		!reflect.DeepEqual(definition.ProviderOptions, tool.ProviderOptions()) {
		t.Fatalf("tool definition changed: %+v", definition)
	}
}

func TestToolDefinitionAssertionsRejectChangedNamesAndOptions(t *testing.T) {
	rejectsAgentMutation(t, "tool.go", "Name:            info.Name,",
		"Name:            \"changed\",",
		"TestToolDefinitionPreservesNativeSchemaAndOptions", "tool definition changed")
	rejectsAgentMutation(t, "tool.go", "ProviderOptions: tool.ProviderOptions(),",
		"ProviderOptions: nil,",
		"TestToolDefinitionPreservesNativeSchemaAndOptions", "tool definition changed")
}
