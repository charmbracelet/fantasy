package object

import (
	"bytes"
	"encoding/json/v2"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/api/generatecontent"
	"charm.land/fantasy/v2/api/messages"
	"charm.land/fantasy/v2/api/responses"
	"charm.land/fantasy/v2/internal/cassette"
)

// These tests replay fantasy v1's recorded structured-output calls (see
// testdata/cassettes/v1object/README.md) through v2 clients, and compare
// the object with the one the recording's own bytes decode to.

type book struct {
	Title  string `json:"title" description:"The book title"`
	Author struct {
		Name        string `json:"name" description:"Author's name"`
		Nationality string `json:"nationality" description:"Author's nationality"`
	} `json:"author"`
	Genres        []string `json:"genres" description:"List of genres"`
	PublishedYear int      `json:"published_year" description:"Year the book was published"`
}

type replayCase struct {
	dir  string
	api  string
	mode Mode
}

var replayCases = []replayCase{
	{"TestOpenAIObjectGeneration/openai-gpt-4o", "chat", ModeNative},
	{"TestOpenAIObjectGeneration/openai-gpt-5", "chat", ModeNative},
	{"TestOpenAIResponsesObjectGeneration/openai-gpt-4o", "responses", ModeNative},
	{"TestAnthropicObjectGeneration/claude-sonnet-4", "messages", ModeTool},
	{"TestGoogleObjectGeneration/gemini-2.5-flash", "gemini", ModeNative},
	{"TestOpenAICompatObjectGeneration/xai-grok-4-fast", "chat", ModeTool},
}

func (c replayCase) client(rp http.RoundTripper) fantasy.Model {
	h := &http.Client{Transport: rp}
	switch c.api {
	case "chat":
		m := chatcompletions.New("https://api.example.test/v1", "k")
		m.Transport.HTTP = h
		return m
	case "responses":
		m := responses.New("k")
		m.Transport.HTTP = h
		return m
	case "messages":
		m := messages.New("k")
		m.Transport.HTTP = h
		return m
	}
	m := generatecontent.New("k")
	m.Transport.HTTP = h
	return m
}

// recorded reads what the model said out of a recorded response body,
// with generic JSON decoding and none of this repository's decoders: the
// reply text, or for a tool call its input.
func recorded(t *testing.T, api, body string, stream bool) (payload string, inputTokens float64) {
	t.Helper()
	var docs []map[string]any
	if stream {
		for line := range strings.SplitSeq(body, "\n") {
			if data, ok := strings.CutPrefix(line, "data:"); ok && strings.HasPrefix(strings.TrimSpace(data), "{") {
				var m map[string]any
				if err := json.Unmarshal([]byte(data), &m); err != nil {
					t.Fatal(err)
				}
				docs = append(docs, m)
			}
		}
	} else {
		var m map[string]any
		if err := json.Unmarshal([]byte(body), &m); err != nil {
			t.Fatal(err)
		}
		docs = append(docs, m)
	}
	get := func(m map[string]any, path ...string) any {
		var cur any = m
		for _, p := range path {
			mm, ok := cur.(map[string]any)
			if !ok {
				return nil
			}
			cur = mm[p]
		}
		return cur
	}
	var text, args strings.Builder
	for _, m := range docs {
		switch api {
		case "chat":
			for _, c := range get(m, "choices").([]any) {
				c := c.(map[string]any)
				for _, key := range []string{"delta", "message"} {
					if s, _ := get(c, key, "content").(string); s != "" {
						text.WriteString(s)
					}
					tcs, _ := get(c, key, "tool_calls").([]any)
					for _, tc := range tcs {
						s, _ := get(tc.(map[string]any), "function", "arguments").(string)
						args.WriteString(s)
					}
				}
			}
			if u, ok := get(m, "usage", "prompt_tokens").(float64); ok {
				inputTokens = u
			}
		case "responses":
			if d, _ := m["delta"].(string); m["type"] == "response.output_text.delta" {
				text.WriteString(d)
			}
			if !stream {
				for _, o := range m["output"].([]any) {
					cs, _ := o.(map[string]any)["content"].([]any)
					for _, c := range cs {
						if s, _ := c.(map[string]any)["text"].(string); c.(map[string]any)["type"] == "output_text" {
							text.WriteString(s)
						}
					}
				}
			}
		case "messages":
			if s, _ := get(m, "delta", "partial_json").(string); s != "" {
				args.WriteString(s)
			}
			cs, _ := m["content"].([]any)
			for _, c := range cs {
				if c.(map[string]any)["type"] == "tool_use" {
					b, _ := json.Marshal(c.(map[string]any)["input"], json.Deterministic(true))
					args.Write(b)
				}
			}
		case "gemini":
			cands, _ := m["candidates"].([]any)
			for _, c := range cands {
				ps, _ := get(c.(map[string]any), "content", "parts").([]any)
				for _, p := range ps {
					if s, _ := p.(map[string]any)["text"].(string); s != "" && p.(map[string]any)["thought"] != true {
						text.WriteString(s)
					}
				}
			}
		}
	}
	if args.Len() > 0 {
		return args.String(), inputTokens
	}
	return text.String(), inputTokens
}

func replay[T any](t *testing.T, tc replayCase, file, name string) {
	t.Helper()
	stream := strings.HasSuffix(file, "_streaming.json")
	is, err := cassette.Load(filepath.Join("..", "testdata", "cassettes", "v1object", tc.dir, file))
	if err != nil {
		t.Fatal(err)
	}
	payload, inputTokens := recorded(t, tc.api, string(is[0].ResponseBody()), stream)
	var want T
	if err := json.Unmarshal([]byte(payload), &want); err != nil {
		t.Fatalf("the recorded payload %q does not decode: %v", payload, err)
	}
	var wantTree any
	if err := json.Unmarshal([]byte(payload), &wantTree); err != nil {
		t.Fatal(err)
	}
	var req struct {
		Model string `json:"model"`
	}
	json.Unmarshal([]byte(is[0].Request.Body), &req)
	if req.Model == "" { // generateContent names the model in the URL
		_, rest, _ := strings.Cut(is[0].Request.URL, "/models/")
		req.Model, _, _ = strings.Cut(rest, ":")
	}
	call := Call{Request: fantasy.Request{Model: req.Model, Messages: []fantasy.Message{fantasy.User("recorded prompt")}, MaxTokens: 4000}, Name: name, Mode: tc.mode}

	check := func(t *testing.T, res *Result[T], rp *cassette.Replayer) {
		t.Helper()
		if !reflect.DeepEqual(res.Object, want) {
			t.Errorf("Object = %+v\n  want %+v", res.Object, want)
		}
		var gotTree any
		if err := json.Unmarshal(res.Raw, &gotTree); err != nil || !reflect.DeepEqual(gotTree, wantTree) {
			t.Errorf("Raw %q does not hold the recorded payload %q (%v)", res.Raw, payload, err)
		}
		if tc.mode != ModeTool && string(res.Raw) != strings.TrimSpace(payload) {
			t.Errorf("Raw = %q, recorded text %q", res.Raw, payload)
		}
		if res.Attempts != 1 || res.Usage.OutputTokens == 0 || res.Usage.InputTokens == 0 || res.Finish == fantasy.FinishUnknown || res.Info.ID == "" {
			t.Errorf("result metadata %+v", res)
		}
		if inputTokens != 0 && res.Usage.InputTokens != int64(inputTokens) {
			t.Errorf("InputTokens = %d, recorded %v", res.Usage.InputTokens, inputTokens)
		}
		sent := string(rp.Sent[0])
		switch tc.mode {
		case ModeTool:
			if !strings.Contains(sent, `"`+name+`"`) || !strings.Contains(sent, `"required"`) {
				t.Errorf("request does not carry the %s tool: %.300s", name, sent)
			}
		default:
			if !strings.Contains(sent, `"required"`) || !strings.Contains(sent, `"additionalProperties":false`) {
				t.Errorf("request does not carry the schema: %.300s", sent)
			}
		}
	}

	t.Run("generate", func(t *testing.T) {
		rp := cassette.NewReplayer(is)
		res, err := Generate[T](t.Context(), tc.client(rp), call)
		if err != nil {
			t.Fatal(err)
		}
		check(t, res, rp)
	})
	t.Run("stream", func(t *testing.T) {
		minPartials := 1
		if stream && tc.dir == "TestOpenAIObjectGeneration/openai-gpt-4o" && name == "Book" {
			minPartials = 8 // the recording sends the object in dozens of small deltas
		}
		rp := cassette.NewReplayer(is)
		s := Stream[T](t.Context(), tc.client(rp), call)
		var last T
		n := 0
		for p, err := range s.Partial() {
			if err != nil {
				t.Fatalf("partial %d: %v", n, err)
			}
			last = p
			n++
		}
		if n == 0 || !reflect.DeepEqual(last, want) {
			t.Errorf("%d partials, last %+v, want %+v", n, last, want)
		}
		if n < minPartials {
			t.Errorf("%d partials, want at least %d", n, minPartials)
		}
		res, err := s.Result()
		if err != nil {
			t.Fatal(err)
		}
		check(t, res, rp)
	})
}

func TestReplayV1Cassettes(t *testing.T) {
	for _, tc := range replayCases {
		for _, f := range []string{"simple_object.json", "simple_object_streaming.json", "complex_object.json", "complex_object_streaming.json"} {
			t.Run(tc.dir+"/"+strings.TrimSuffix(f, ".json"), func(t *testing.T) {
				if strings.HasPrefix(f, "simple") {
					replay[person](t, tc, f, "Person")
				} else {
					replay[book](t, tc, f, "Book")
				}
			})
		}
	}
}

// TestReplayRecordedBytesRoundTrip guards the replay itself: the cassettes
// hold a payload for every case, so a test that decoded nothing could not
// pass by accident.
func TestReplayRecordedBytesRoundTrip(t *testing.T) {
	for _, tc := range replayCases {
		is, err := cassette.Load(filepath.Join("..", "testdata", "cassettes", "v1object", tc.dir, "simple_object.json"))
		if err != nil {
			t.Fatal(err)
		}
		payload, _ := recorded(t, tc.api, string(is[0].ResponseBody()), false)
		if !bytes.Contains([]byte(payload), []byte("Alice")) {
			t.Errorf("%s: recorded payload %q", tc.dir, payload)
		}
	}
}
