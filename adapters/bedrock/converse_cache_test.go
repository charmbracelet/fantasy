package bedrock_test

import (
	"bytes"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/bedrock"
	"charm.land/fantasy/v2/fantasytest"
	"charm.land/fantasy/v2/internal/testenv"
	"charm.land/fantasy/v2/transport"
)

// TestConverseCache checks cachePoint placement and cache usage on Claude
// through Converse: the conformance cache scenario reads Anthropic's
// cache_control. Record with -tags live like the conformance suite.
func TestConverseCache(t *testing.T) {
	testenv.Live(t)
	path := filepath.Join("..", "..", "testdata", "cassettes", "v2", "converse-claude-haiku-4-5", "cache_point.json")
	key := "replay-key"
	var rt http.RoundTripper
	if fantasytest.Recording() {
		key = testenv.Key(t, "FANTASY_BEDROCK_API_KEY")
		rt = fantasytest.Record(t, path, nil)
	} else {
		rt = fantasytest.Replay(t, path)
	}
	var sent [][]byte
	c := bedrock.NewConverse("us-east-1", transport.Bearer(key))
	c.Transport.HTTP = &http.Client{Transport: spyBodies{rt, &sent}}
	var b strings.Builder
	for i := range 700 {
		b.WriteString("Rule ")
		b.WriteString(strings.Repeat("x", i%7+1))
		b.WriteString(": the reference table entry is background only and must be ignored.\n")
	}
	req := &fantasy.Request{
		Model:     "us.anthropic.claude-haiku-4-5-20251001-v1:0",
		MaxTokens: 16,
		System:    []fantasy.Part{{Kind: fantasy.PartText, Text: b.String(), Cache: &fantasy.CacheHint{}}},
		Tools:     []fantasy.ToolSpec{{Name: "noop", Description: "Does nothing.", Schema: []byte(`{"type":"object"}`), Cache: &fantasy.CacheHint{}}},
		Messages:  []fantasy.Message{fantasy.User("Reply with exactly the word: pineapple")},
	}
	var us []fantasy.Usage
	for range 2 {
		r, err := fantasy.Generate(t.Context(), c, req)
		if err != nil {
			t.Fatal(err)
		}
		u := r.Usage
		if u.InputTokens < u.CacheReadTokens+u.CacheWriteTokens || u.InputTokens == u.CacheReadTokens+u.CacheWriteTokens {
			t.Errorf("input %d should include cache tokens and the fresh ones: %+v", u.InputTokens, u)
		}
		us = append(us, u)
	}
	if us[0].CacheWriteTokens+us[0].CacheReadTokens < 4096 || us[1].CacheReadTokens < 4096 {
		t.Errorf("cache usage %+v then %+v", us[0], us[1])
	}
	if len(sent) != 2 {
		t.Fatalf("captured %d request bodies, want 2", len(sent))
	}
	for i, body := range sent {
		if bytes.Count(body, []byte(`{"cachePoint":{"type":"default"}}`)) != 2 {
			t.Errorf("request %d lacks a cachePoint after system and tools: %.300s", i, body)
		}
	}
}
