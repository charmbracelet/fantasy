package bedrock_test

import (
	"encoding/json/v2"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/bedrock"
	"charm.land/fantasy/v2/api/responses"
	"charm.land/fantasy/v2/internal/cassette"
	"charm.land/fantasy/v2/internal/providertest"
	"charm.land/fantasy/v2/internal/testenv"
)

// responsesClient records to, or replays, testdata/cassettes/v2/bedrock-responses/<test>.json.
func responsesClient(t *testing.T) *responses.Client {
	t.Helper()
	path := "../../testdata/cassettes/v2/bedrock-responses/" + t.Name() + ".json"
	key := "replay-key"
	var rt http.RoundTripper
	if providertest.Recording() {
		key = testenv.Key(t, "FANTASY_BEDROCK_API_KEY")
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
	c := bedrock.NewResponses("us-east-1", bedrock.APIKey(key))
	c.HTTP = &http.Client{Transport: spyBodies{rt, &sentBodies}}
	sentBodies = nil
	return c
}

var sentBodies [][]byte // tests using responsesClient do not run in parallel

type spyBodies struct {
	rt   http.RoundTripper
	sent *[][]byte
}

func (s spyBodies) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.GetBody != nil {
		b, _ := r.GetBody()
		body, _ := io.ReadAll(b)
		b.Close()
		*s.sent = append(*s.sent, body)
	}
	return s.rt.RoundTrip(r)
}

// TestResponsesReasoningReplay checks stateless encrypted reasoning
// replay end to end: the reasoning item goes back with its id, encrypted
// content and summary, directly before the answer it led to, and the API
// accepts it.
func TestResponsesReasoningReplay(t *testing.T) {
	c := responsesClient(t)
	req := &fantasy.Request{
		Model:     "global.openai.gpt-6-luna",
		MaxTokens: 1024,
		Reasoning: &fantasy.ReasoningConfig{Effort: fantasy.EffortMedium},
		Messages:  []fantasy.Message{fantasy.User("Is 391 prime? Think, then answer yes or no.")},
	}
	r1, err := fantasy.Generate(t.Context(), c, req)
	if err != nil {
		t.Fatal(err)
	}
	var rs *fantasy.Reasoning
	for _, p := range r1.Message.Parts {
		if p.Kind == fantasy.PartReasoning {
			rs = p.Reasoning
		}
	}
	if rs == nil || len(rs.Encrypted) == 0 || !strings.HasPrefix(string(rs.Signature), "rs_") || rs.Producer != "responses:global.openai.gpt-6-luna" {
		t.Fatalf("first reply reasoning %+v", rs)
	}
	if !strings.Contains(strings.ToLower(r1.Text()), "no") || r1.Usage.ReasoningTokens == 0 {
		t.Fatalf("answer %q usage %+v", r1.Text(), r1.Usage)
	}
	req.Messages = append(req.Messages, r1.Message, fantasy.User("What are its two prime factors? Reply with just the two numbers."))
	r2, err := fantasy.Generate(t.Context(), c, req)
	if err != nil {
		t.Fatal(err)
	}
	if got := r2.Text(); !strings.Contains(got, "17") || !strings.Contains(got, "23") {
		t.Errorf("follow-up %q", got)
	}
	var w struct {
		Include []string         `json:"include"`
		Input   []map[string]any `json:"input"`
	}
	if err := json.Unmarshal(sentBodies[1], &w); err != nil {
		t.Fatal(err)
	}
	if len(w.Include) != 1 || w.Include[0] != responses.IncludeEncryptedReasoning {
		t.Errorf("include %v", w.Include)
	}
	var types []string
	for _, it := range w.Input {
		types = append(types, anyString(it["type"])+"/"+anyString(it["role"]))
	}
	if strings.Join(types, " ") != "/user reasoning/ message/assistant /user" {
		t.Fatalf("input items %v", types)
	}
	if it := w.Input[1]; it["id"] != string(rs.Signature) || it["encrypted_content"] != string(rs.Encrypted) {
		t.Errorf("replayed reasoning %v", it)
	}
}

func anyString(v any) string {
	s, _ := v.(string)
	return s
}
