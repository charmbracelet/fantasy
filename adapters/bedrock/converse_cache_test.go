package bedrock_test

import (
	"bytes"
	"errors"
	"io/fs"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/bedrock"
	"charm.land/fantasy/v2/internal/cassette"
	"charm.land/fantasy/v2/internal/providertest"
	"charm.land/fantasy/v2/internal/testenv"
)

// TestConverseCache checks cachePoint placement and cache usage on Claude
// through Converse: the providertest cache scenario reads Anthropic's
// cache_control. Record with -tags live like the conformance suite.
func TestConverseCache(t *testing.T) {
	path := filepath.Join("..", "..", "testdata", "cassettes", "v2", "converse-claude-haiku-4-5", "cache_point.json")
	c := bedrock.NewConverse("us-east-1", bedrock.APIKey("replay-key"))
	var sent func() [][]byte
	if providertest.Recording() {
		c = bedrock.NewConverse("us-east-1", bedrock.APIKey(testenv.Key(t, "FANTASY_BEDROCK_API_KEY")))
		rec := &cassette.Recorder{}
		c.HTTP = &http.Client{Transport: rec}
		t.Cleanup(func() {
			if err := rec.Save(path); err != nil {
				t.Error(err)
			}
		})
	} else {
		is, err := cassette.Load(path)
		if errors.Is(err, fs.ErrNotExist) {
			t.Skip("no cassette; record with -tags live")
		}
		if err != nil {
			t.Fatal(err)
		}
		rp := cassette.NewReplayer(is)
		c.HTTP = &http.Client{Transport: rp}
		sent = func() [][]byte { return rp.Sent }
		t.Cleanup(func() {
			for i := range rp.Sent {
				for _, d := range providertest.BodyDiff(rp.Sent[i], []byte(is[i].Request.Body)) {
					t.Errorf("request %d body: %s", i, d)
				}
			}
		})
	}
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
	if sent != nil {
		for i, body := range sent() {
			if bytes.Count(body, []byte(`{"cachePoint":{"type":"default"}}`)) != 2 {
				t.Errorf("request %d lacks a cachePoint after system and tools: %.300s", i, body)
			}
		}
	}
}
