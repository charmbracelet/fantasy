package codex_test

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/codex"
	"charm.land/fantasy/v2/api/responses"
	"charm.land/fantasy/v2/internal/cassette"
	"charm.land/fantasy/v2/internal/providertest"
	"charm.land/fantasy/v2/internal/testenv"
)

type bodies struct {
	rt   http.RoundTripper
	sent [][]byte
}

func (b *bodies) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.GetBody != nil {
		rc, _ := r.GetBody()
		body, _ := io.ReadAll(rc)
		rc.Close()
		b.sent = append(b.sent, body)
	}
	return b.rt.RoundTrip(r)
}

// client records to, or replays, testdata/cassettes/v2/codex/<test>.json.
func client(t *testing.T) (*responses.Client, *bodies) {
	t.Helper()
	path := "../../testdata/cassettes/v2/codex/" + t.Name() + ".json"
	tok, account := "replay-key", "replay-account"
	var rt http.RoundTripper
	if providertest.Recording() {
		tok = testenv.Key(t, "FANTASY_OPENAI_OAUTH_ACCESS_TOKEN")
		account = testenv.Key(t, "FANTASY_OPENAI_OAUTH_ACCOUNT_ID")
		rec := &cassette.Recorder{}
		t.Cleanup(func() {
			if err := rec.Save(path); err != nil {
				t.Error(err)
			}
		})
		rt = rec
	} else {
		is, err := cassette.Load(path)
		if errors.Is(err, fs.ErrNotExist) {
			t.Skipf("no cassette %s; record with -tags live", path)
		}
		if err != nil {
			t.Fatal(err)
		}
		rt = cassette.NewReplayer(is)
	}
	b := &bodies{rt: rt}
	c := codex.New(tok, account)
	c.HTTP = &http.Client{Transport: b}
	return c, b
}

// TestReasoningReplay checks the v1 replay bugs (#406, #411) against the
// live backend: encrypted reasoning, persisted as JSON, goes back with
// store false directly before the function call it led to, and the
// backend accepts it.
func TestReasoningReplay(t *testing.T) {
	c, sent := client(t)
	req := &fantasy.Request{
		Model:     "gpt-6-luna",
		System:    []fantasy.Part{fantasy.TextPart("Factor numbers in your head. Use the add tool for every addition.")},
		Reasoning: &fantasy.ReasoningConfig{Effort: fantasy.EffortHigh},
		Tools: []fantasy.ToolSpec{{Name: "add", Description: "Add two integers.",
			Schema: jsontext.Value(`{"type":"object","properties":{"a":{"type":"integer"},"b":{"type":"integer"}},"required":["a","b"]}`)}},
		Messages: []fantasy.Message{fantasy.User("8633 is the product of two primes. Find them, then add them.")},
	}
	r1, err := fantasy.Generate(t.Context(), c, req)
	if err != nil {
		t.Fatal(err)
	}
	var rs *fantasy.Reasoning
	calls := r1.Message.ToolCalls()
	for _, p := range r1.Message.Parts {
		if p.Kind == fantasy.PartReasoning && rs == nil {
			rs = p.Reasoning
		}
	}
	if rs == nil || len(rs.Encrypted) == 0 || !strings.HasPrefix(string(rs.Signature), "rs_") || len(calls) != 1 || r1.Finish != fantasy.FinishToolCalls {
		t.Fatalf("first reply %s", mustJSON(r1.Message))
	}
	var in struct {
		A int `json:"a"`
		B int `json:"b"`
	}
	if err := json.Unmarshal(calls[0].Input, &in); err != nil {
		t.Fatal(err)
	}
	// Persist and reload the history, as an app would between turns.
	var history []fantasy.Message
	if err := json.Unmarshal([]byte(mustJSON(append(req.Messages, r1.Message))), &history); err != nil {
		t.Fatal(err)
	}
	req.Messages = append(history, fantasy.Message{Role: fantasy.RoleTool, Parts: []fantasy.Part{fantasy.ToolResultPart(fantasy.ToolResult{
		CallID: calls[0].ID, Name: "add", Parts: []fantasy.Part{fantasy.TextPart(strconv.Itoa(in.A + in.B))}})}})
	r2, err := fantasy.Generate(t.Context(), c, req)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r2.Text(), "186") {
		t.Errorf("answer %q", r2.Text())
	}
	var w struct {
		Include []string         `json:"include"`
		Input   []map[string]any `json:"input"`
	}
	if err := json.Unmarshal(sent.sent[1], &w); err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, it := range w.Input {
		s, _ := it["type"].(string)
		types = append(types, s)
	}
	// Every reasoning item precedes the call; the first one is ours.
	got := strings.Join(types, " ")
	if !strings.HasPrefix(got, " reasoning") || !strings.HasSuffix(got, "reasoning function_call function_call_output") {
		t.Errorf("input items %q", got)
	}
	if it := w.Input[1]; it["id"] != string(rs.Signature) || it["encrypted_content"] != string(rs.Encrypted) {
		t.Errorf("replayed reasoning %v", it)
	}
	if len(w.Include) != 1 || w.Include[0] != responses.IncludeEncryptedReasoning {
		t.Errorf("include %v", w.Include)
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
