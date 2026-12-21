package messages_test

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/agent"
	"charm.land/fantasy/v2/api/messages"
	"charm.land/fantasy/v2/fantasytest"
	"charm.land/fantasy/v2/fantasytest/conformance"
	"charm.land/fantasy/v2/internal/cassette"
	"charm.land/fantasy/v2/internal/testenv"
	"charm.land/fantasy/v2/internal/wirecheck"
)

const cassettes = "../../testdata/cassettes/v2/anthropic"

// TestConformance replays testdata/cassettes/v2/anthropic; record with
// go test -tags live -run Conformance ./api/messages.
func TestConformance(t *testing.T) {
	testenv.Live(t)
	conformance.Conformance(t, conformance.Target{
		Dir:   cassettes,
		API:   messages.API,
		Model: "claude-haiku-4-5-20251001",
		Key:   testenv.LiveKey(t, "FANTASY_ANTHROPIC_API_KEY"),
		New: func(key string, rt http.RoundTripper) fantasy.Model {
			c := messages.New(key)
			c.Transport.HTTP = &http.Client{Transport: rt}
			return c
		},
		UnknownModel:  conformance.UnknownModel{Model: "claude-does-not-exist-1", Kind: fantasy.ErrNotFound}, // 404 not_found_error
		ReportsCache:  true,
		CheckRequests: wirecheck.Anthropic,
		Reasoning:     conformance.ReasoningSigned,
		// The opt-in citations scenario replays citations.json, whose
		// responses are the web search stream recorded for v1 as
		// testdata/cassettes/TestAnthropicWebSearch/stream.json (Anthropic
		// sent no citations for the v2 web_search recording); its requests
		// are what this client sends for the scenario.
		OptIn:     []string{conformance.ScenarioCitations},
		WebSearch: webSearch,
	})
}

// webSearch adds Anthropic's server-side web search to req, which makes
// the model cite web sources.
func webSearch(req *fantasy.Request) {
	req.SetOption(&messages.Options{Tools: []messages.Tool{{
		Type: "web_search_20250305", Name: "web_search",
		Extra: map[string]jsontext.Value{"max_uses": jsontext.Value("1")},
	}}})
}

// bodies keeps each request body before the recorder or replayer.
type bodies struct {
	next http.RoundTripper
	mu   sync.Mutex
	sent [][]byte
}

func (b *bodies) RoundTrip(r *http.Request) (*http.Response, error) {
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	b.mu.Lock()
	b.sent = append(b.sent, body)
	b.mu.Unlock()
	return b.next.RoundTrip(r)
}

// TestWebSearch checks Anthropic's server-side web search through the
// agent: the server_tool_use and web_search_tool_result blocks come back
// as provider parts the agent does not run, and go back verbatim on the
// next turn. It lives here, not in fantasytest, because those block
// types are Anthropic's.
func TestWebSearch(t *testing.T) {
	testenv.Live(t)
	path := cassettes + "/web_search.json"
	key := "replay-key"
	var rt http.RoundTripper
	if fantasytest.Recording() {
		key = testenv.LiveKey(t, "FANTASY_ANTHROPIC_API_KEY")
		rt = fantasytest.Record(t, path, nil)
	} else {
		rt = fantasytest.Replay(t, path)
	}
	sent := &bodies{next: rt}
	c := messages.New(key)
	c.Transport.HTTP = &http.Client{Transport: sent}
	a := &agent.Agent{Model: fantasytest.Check(t, messages.API, c), Request: fantasy.Request{
		Model:     "claude-haiku-4-5-20251001",
		MaxTokens: 1024,
		Options: []fantasy.Option{&messages.Options{Tools: []messages.Tool{{
			Type: "web_search_20250305", Name: "web_search",
			Extra: map[string]jsontext.Value{"max_uses": jsontext.Value("1")},
		}}}},
	}}
	run := func(s *agent.State) {
		t.Helper()
		steps := 0
		for ev, err := range a.Run(t.Context(), s) {
			if err != nil {
				t.Fatalf("agent run: %v", err)
			}
			if _, ok := ev.(agent.ToolStart); ok {
				t.Errorf("the agent saw a server-side call: %+v", ev)
			}
			if _, ok := ev.(agent.StepDone); ok {
				if steps++; steps > 8 { // each step bills when recording
					t.Fatal("agent ran more than 8 steps")
				}
			}
		}
	}
	last := func(s *agent.State) string { return strings.ToLower(s.Messages[len(s.Messages)-1].Text()) }

	s := &agent.State{Messages: []fantasy.Message{fantasy.User("Use web search once to find which city is the capital of Japan. Then answer with just the city name.")}}
	run(s)
	types := map[string]int{}
	var raw []jsontext.Value
	for _, p := range s.Messages[1].Parts {
		if p.Kind == fantasy.PartProvider {
			types[p.Provider.Type]++
			raw = append(raw, p.Provider.Data)
		}
	}
	if types["server_tool_use"] == 0 || types["web_search_tool_result"] == 0 {
		t.Fatalf("provider parts %v", types)
	}
	if !strings.Contains(last(s), "tokyo") {
		t.Errorf("answer %q", last(s))
	}
	s.Messages = append(s.Messages, fantasy.User("Which city was that? Reply with one word."))
	n := len(sent.sent)
	run(s)
	if !strings.Contains(last(s), "tokyo") {
		t.Errorf("turn 2 answer %q", last(s))
	}
	if len(sent.sent) <= n {
		t.Fatal("no second request")
	}
	var w struct {
		Messages []struct {
			Content []jsontext.Value `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(sent.sent[n], &w); err != nil || len(w.Messages) < 2 {
		t.Fatalf("turn 2 request: %v", err)
	}
	var replayed []jsontext.Value
	for _, c := range w.Messages[1].Content {
		var b struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(c, &b)
		if types[b.Type] > 0 {
			replayed = append(replayed, c)
		}
	}
	if len(replayed) != len(raw) {
		t.Fatalf("replayed %d provider blocks, want %d", len(replayed), len(raw))
	}
	for i := range raw {
		if d := cassette.BodyDiff(replayed[i], raw[i]); len(d) > 0 {
			t.Errorf("provider block %d changed on replay: %v", i, d)
		}
	}
}
