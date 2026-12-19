package object

import (
	"bytes"
	"encoding/json/v2"
	"maps"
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

// recordedPerson has the schema descriptions v1's recording sent; the
// shared person type in helpers_test.go describes only the name.
type recordedPerson struct {
	Name string `json:"name" description:"The person's name"`
	Age  int    `json:"age" description:"The person's age"`
	City string `json:"city" description:"The city where the person lives"`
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

// rec is what a recorded response says, read with generic JSON decoding
// and none of this repository's decoders.
type rec struct {
	payload string // the reply text, or for a tool call its input
	id      string
	finish  string // the API's own finish word
	// Token counts as fantasy.Usage defines them: input includes cache
	// reads, output includes reasoning.
	input, output, reasoning, cacheRead int64
}

// finishTable is what each recorded finish word must map to, written out
// so a wrong mapping in a decoder fails. A word missing from it fails the
// test. The key is the api, then the recorded word.
var finishTable = map[string]fantasy.FinishReason{
	"chat/stop":           fantasy.FinishStop,
	"chat/tool_calls":     fantasy.FinishToolCalls,
	"responses/completed": fantasy.FinishStop,
	"messages/tool_use":   fantasy.FinishToolCalls,
	"messages/end_turn":   fantasy.FinishStop,
	"gemini/STOP":         fantasy.FinishStop,
}

func num(v any) int64 { f, _ := v.(float64); return int64(f) }

func recorded(t *testing.T, api, body string, stream bool) rec {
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
	var r rec
	var text, args strings.Builder
	var usage map[string]any // the last usage object, which is cumulative
	for _, m := range docs {
		switch api {
		case "chat":
			if r.id == "" {
				r.id, _ = m["id"].(string)
			}
			for _, c := range get(m, "choices").([]any) {
				c := c.(map[string]any)
				if fr, _ := c["finish_reason"].(string); fr != "" {
					r.finish = fr
				}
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
			if u, ok := m["usage"].(map[string]any); ok {
				usage = u
			}
		case "responses":
			if d, _ := m["delta"].(string); m["type"] == "response.output_text.delta" {
				text.WriteString(d)
			}
			// A plain reply is the response; a stream ends with it nested.
			resp := m
			if m["type"] == "response.completed" {
				resp, _ = m["response"].(map[string]any)
			} else if stream {
				resp = nil
			}
			if resp != nil {
				if id, _ := resp["id"].(string); id != "" && r.id == "" {
					r.id = id
				}
				if st, _ := resp["status"].(string); st != "" && st != "in_progress" {
					r.finish = st
				}
				if u, ok := resp["usage"].(map[string]any); ok {
					usage = u
				}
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
			// A plain reply carries everything at the top; a stream spreads
			// it over message_start and message_delta.
			if id, _ := m["id"].(string); id != "" && r.id == "" {
				r.id = id
			}
			if id, _ := get(m, "message", "id").(string); id != "" && r.id == "" {
				r.id = id
			}
			if sr, _ := m["stop_reason"].(string); sr != "" {
				r.finish = sr
			}
			if sr, _ := get(m, "delta", "stop_reason").(string); sr != "" {
				r.finish = sr
			}
			for _, u := range []any{m["usage"], get(m, "message", "usage")} {
				if u, ok := u.(map[string]any); ok {
					if usage == nil {
						usage = map[string]any{}
					}
					for k, v := range u { // later non-zero counts replace earlier
						if num(v) != 0 || usage[k] == nil {
							usage[k] = v
						}
					}
				}
			}
		case "gemini":
			if r.id == "" {
				r.id, _ = m["responseId"].(string)
			}
			cands, _ := m["candidates"].([]any)
			for _, c := range cands {
				if fr, _ := c.(map[string]any)["finishReason"].(string); fr != "" {
					r.finish = fr
				}
				ps, _ := get(c.(map[string]any), "content", "parts").([]any)
				for _, p := range ps {
					if s, _ := p.(map[string]any)["text"].(string); s != "" && p.(map[string]any)["thought"] != true {
						text.WriteString(s)
					}
				}
			}
			if u, ok := m["usageMetadata"].(map[string]any); ok {
				usage = u
			}
		}
	}
	if usage == nil {
		t.Fatalf("%s: the recording has no usage", api)
	}
	switch api {
	case "chat":
		// total_tokens - prompt_tokens is the output on servers that count
		// reasoning inside completion_tokens and on those that do not.
		r.input = num(usage["prompt_tokens"])
		r.output = num(usage["total_tokens"]) - r.input
		r.reasoning = num(get(usage, "completion_tokens_details", "reasoning_tokens"))
		r.cacheRead = num(get(usage, "prompt_tokens_details", "cached_tokens"))
	case "responses":
		r.input = num(usage["input_tokens"])
		r.output = num(usage["output_tokens"])
		r.reasoning = num(get(usage, "output_tokens_details", "reasoning_tokens"))
		r.cacheRead = num(get(usage, "input_tokens_details", "cached_tokens"))
	case "messages":
		r.cacheRead = num(usage["cache_read_input_tokens"])
		r.input = num(usage["input_tokens"]) + r.cacheRead + num(usage["cache_creation_input_tokens"])
		r.output = num(usage["output_tokens"])
	case "gemini":
		r.input = num(usage["promptTokenCount"])
		r.reasoning = num(usage["thoughtsTokenCount"])
		r.output = num(usage["candidatesTokenCount"]) + r.reasoning
		r.cacheRead = num(usage["cachedContentTokenCount"])
	}
	if r.input == 0 || r.output == 0 || r.finish == "" || r.id == "" {
		t.Fatalf("%s: incomplete recording: %+v", api, r)
	}
	if args.Len() > 0 {
		r.payload = args.String()
	} else {
		r.payload = text.String()
	}
	return r
}

// promptOf reads the user's text out of a recorded request.
func promptOf(t *testing.T, api, body string) string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatal(err)
	}
	first := func(v any) map[string]any { return v.([]any)[0].(map[string]any) }
	var s string
	switch api {
	case "chat":
		s, _ = first(m["messages"])["content"].(string)
	case "responses":
		s, _ = first(first(m["input"])["content"])["text"].(string)
	case "messages":
		s, _ = first(first(m["messages"])["content"])["text"].(string)
	case "gemini":
		s, _ = first(first(m["contents"])["parts"])["text"].(string)
	}
	if s == "" {
		t.Fatalf("no prompt in the recorded %s request", api)
	}
	return s
}

func replay[T any](t *testing.T, tc replayCase, file, name string) {
	t.Helper()
	stream := strings.HasSuffix(file, "_streaming.json")
	is, err := cassette.Load(filepath.Join("..", "testdata", "cassettes", "v1object", tc.dir, file))
	if err != nil {
		t.Fatal(err)
	}
	rc := recorded(t, tc.api, string(is[0].ResponseBody()), stream)
	payload := rc.payload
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
	call := Call{Request: fantasy.Request{Model: req.Model, Messages: []fantasy.Message{fantasy.User(promptOf(t, tc.api, is[0].Request.Body))}, MaxTokens: 4000}, Name: name, Mode: tc.mode}
	if strings.Contains(is[0].Request.Body, `"max_completion_tokens"`) {
		call.Request.Options = []fantasy.Option{&chatcompletions.Options{MaxCompletionTokens: true}}
	}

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
		if res.Attempts != 1 {
			t.Errorf("Attempts = %d", res.Attempts)
		}
		wantFinish, ok := finishTable[tc.api+"/"+rc.finish]
		if !ok {
			t.Fatalf("recorded finish %q is not in finishTable", rc.finish)
		}
		if res.Finish != wantFinish {
			t.Errorf("Finish = %v, want %v (recorded %q)", res.Finish, wantFinish, rc.finish)
		}
		if res.Info.ID != rc.id {
			t.Errorf("Info.ID = %q, recorded %q", res.Info.ID, rc.id)
		}
		wantUsage := fantasy.Usage{InputTokens: rc.input, OutputTokens: rc.output, ReasoningTokens: rc.reasoning, CacheReadTokens: rc.cacheRead}
		if res.Usage != wantUsage {
			t.Errorf("Usage = %+v, recorded %+v", res.Usage, wantUsage)
		}
		replayChecks++
		for _, d := range cassette.BodyDiff(rp.Sent[0], []byte(is[0].Request.Body)) {
			if why := knownRequestDiff(d, stream); why != "" {
				replayKnown[why]++
				continue
			}
			t.Errorf("request differs from the recorded one: %s", d)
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

// Request differences from v1's recordings that v2 makes on purpose, by
// reason. Every one is counted: a new kind of difference, or a different
// number of a known one, fails TestReplayV1Cassettes.
var (
	replayKnown  = map[string]int{}
	replayChecks int
)

const (
	whyStream   = "v2 always streams, even for Generate; v1 asked for a plain reply"
	whyStrict   = "v2 omits strict unless asked (Options.StrictTools); v1 sent it"
	whyParallel = "v2 omits disable_parallel_tool_use:false, the API default"
	whyAddl     = "v2 adds additionalProperties:false to the schema of a tool or generateContent request"
	whyToolDesc = "v2's object tool has a fixed description; v1 used the schema's"
	whyFormat   = "v2 does not send the schema's description in response_format"
)

// wantReplayKnown is the exact count of each reason over all 48 checks.
var wantReplayKnown = map[string]int{
	whyAddl:     36,
	whyStream:   32,
	whyFormat:   16,
	whyParallel: 8,
	whyStrict:   24,
	whyToolDesc: 16,
}

func knownRequestDiff(d string, stream bool) string {
	switch {
	case !stream && (strings.HasPrefix(d, "$.stream: got true, want null") || strings.HasPrefix(d, "$.stream_options: got")):
		return whyStream
	case strings.Contains(d, ".strict: got null, want "):
		return whyStrict
	case d == "$.tool_choice.disable_parallel_tool_use: got null, want false":
		return whyParallel
	case strings.HasSuffix(d, ".additionalProperties: got false, want null"):
		return whyAddl
	case (strings.HasPrefix(d, "$.tools[0].description: ") || strings.HasPrefix(d, "$.tools[0].function.description: ")) && strings.Contains(d, "got \"Return the result as the input of this tool"):
		return whyToolDesc
	case strings.HasPrefix(d, "$.response_format.json_schema.description: got null"):
		return whyFormat
	}
	return ""
}

func TestReplayV1Cassettes(t *testing.T) {
	clear(replayKnown)
	replayChecks = 0
	for _, tc := range replayCases {
		for _, f := range []string{"simple_object.json", "simple_object_streaming.json", "complex_object.json", "complex_object_streaming.json"} {
			t.Run(tc.dir+"/"+strings.TrimSuffix(f, ".json"), func(t *testing.T) {
				if strings.HasPrefix(f, "simple") {
					replay[recordedPerson](t, tc, f, "Person")
				} else {
					replay[book](t, tc, f, "Book")
				}
			})
		}
	}
	// Only when every case ran: a -run filter would leave counts short.
	if replayChecks == len(replayCases)*4*2 && !maps.Equal(replayKnown, wantReplayKnown) {
		t.Errorf("known request differences changed:\n got %v\nwant %v", replayKnown, wantReplayKnown)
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
		payload := recorded(t, tc.api, string(is[0].ResponseBody()), false).payload
		if !bytes.Contains([]byte(payload), []byte("Alice")) {
			t.Errorf("%s: recorded payload %q", tc.dir, payload)
		}
	}
}
