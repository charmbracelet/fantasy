package adapters_test

import (
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/azure"
	"charm.land/fantasy/v2/adapters/bedrock"
	"charm.land/fantasy/v2/adapters/codex"
	"charm.land/fantasy/v2/adapters/hyper"
	"charm.land/fantasy/v2/adapters/openrouter"
	"charm.land/fantasy/v2/adapters/vercel"
	"charm.land/fantasy/v2/adapters/vertex"
	"charm.land/fantasy/v2/api/chatcompletions"
)

// TestDescribe: every adapter names its provider beside the wire API, also
// under middleware; a bare client names none.
func TestDescribe(t *testing.T) {
	for _, tc := range []struct {
		m             fantasy.Model
		provider, api string
	}{
		{chatcompletions.New("http://localhost/v1", ""), "", "chatcompletions"},
		{openrouter.New("k"), "openrouter", "chatcompletions"},
		{fantasy.WithRetry(fantasy.RetryPolicy{})(openrouter.New("k")), "openrouter", "chatcompletions"},
		{vercel.New("k"), "vercel", "chatcompletions"},
		{hyper.New("k"), "hyper", "chatcompletions"},
		{codex.New(codex.Config{}), "codex", "responses"},
		{azure.NewChatCompletions("res", azure.APIKey("k")), "azure", "chatcompletions"},
		{azure.NewResponses("res", azure.APIKey("k")), "azure", "responses"},
		{bedrock.NewMessages("us-east-1", nil), "bedrock", "messages"},
		{bedrock.NewConverse("us-east-1", nil), "bedrock", "converse"},
		{bedrock.NewChatCompletions("us-east-1", nil), "bedrock", "chatcompletions"},
		{bedrock.NewResponses("us-east-1", nil), "bedrock", "responses"},
		{vertex.NewGenerateContent("p", "global", nil), "vertex", "generatecontent"},
		{vertex.NewGenerateContentExpress("k"), "vertex", "generatecontent"},
		{vertex.NewMessages("p", "global", nil), "vertex", "messages"},
	} {
		if d := fantasy.Describe(tc.m); d.Provider != tc.provider || d.API != tc.api || d.BaseURL == "" {
			t.Errorf("got %+v, want provider %q, api %q", d, tc.provider, tc.api)
		}
	}
}
