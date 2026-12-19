package v1compat

import (
	"testing"

	v1 "charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"
	"charm.land/fantasy/providers/google"
)

// TestTypedChoiceIsDeterministic: reasoning with metadata of two providers
// always takes the same one (Anthropic first).
func TestTypedChoiceIsDeterministic(t *testing.T) {
	opts := v1.ProviderOptions{
		anthropic.Name: &anthropic.ReasoningOptionMetadata{Signature: "S"},
		google.Name:    &google.ReasoningMetadata{Signature: "AAAA"},
	}
	for range 100 {
		p := (&conv{model: "m", names: map[string]string{}}).reasoning("t", opts)
		if p.Reasoning.Producer != "messages:m" {
			t.Fatalf("producer %s", p.Reasoning.Producer)
		}
	}
}
