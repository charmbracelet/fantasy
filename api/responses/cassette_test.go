package responses

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/internal/cassette"
	"charm.land/fantasy/v2/transport"
)

// The v1 cassettes are replayed with expectations parsed from the raw
// recorded bodies by reflective encoding/json/v2, not this package's
// decoder.

type wireItem struct {
	Type      string `json:"type"`
	ID        string `json:"id"`
	Status    string `json:"status"`
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
	Content   []struct {
		Type    string `json:"type"`
		Text    string `json:"text"`
		Refusal string `json:"refusal"`
		// Annotations are an output_text part's, as recorded.
		Annotations []jsontext.Value `json:"annotations"`
	} `json:"content"`
	Summary []struct {
		Text string `json:"text"`
	} `json:"summary"`
	EncryptedContent string         `json:"encrypted_content"`
	Raw              jsontext.Value `json:"-"`
}

type wireResponse struct {
	ID                string           `json:"id"`
	Model             string           `json:"model"`
	Status            string           `json:"status"`
	Output            []jsontext.Value `json:"output"`
	IncompleteDetails *struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
	Usage struct {
		InputTokens        int64 `json:"input_tokens"`
		InputTokensDetails struct {
			CachedTokens int64 `json:"cached_tokens"`
		} `json:"input_tokens_details"`
		OutputTokens        int64 `json:"output_tokens"`
		OutputTokensDetails struct {
			ReasoningTokens int64 `json:"reasoning_tokens"`
		} `json:"output_tokens_details"`
	} `json:"usage"`
}

type expected struct {
	id, model string
	parts     []fantasy.Part
	finish    fantasy.FinishReason
	usage     fantasy.Usage
}

// expectFrom reads the final output items: the JSON reply's output, or
// the stream's output_item.done items in output_index order.
func expectFrom(t *testing.T, in *cassette.Interaction, producer string) expected {
	t.Helper()
	var r wireResponse
	var raws []jsontext.Value
	// A text part's annotations are read from the final output items (the
	// JSON reply's output, or output_item.done): the decoder takes a done
	// item's over the annotation.added events it saw, so those are the
	// expectation here.
	if !in.IsStream() {
		if err := json.Unmarshal(in.ResponseBody(), &r); err != nil {
			t.Fatal(err)
		}
		raws = r.Output
	} else {
		done := map[int]jsontext.Value{}
		n := 0
		for chunk := range strings.SplitSeq(string(in.ResponseBody()), "\n\n") {
			_, data, ok := strings.Cut(chunk, "data: ")
			if !ok || data == "[DONE]" {
				continue
			}
			var ev struct {
				Type        string         `json:"type"`
				OutputIndex int            `json:"output_index"`
				Item        jsontext.Value `json:"item"`
				Response    wireResponse   `json:"response"`
			}
			if err := json.Unmarshal([]byte(data), &ev); err != nil {
				t.Fatalf("%v: %s", err, data)
			}
			switch ev.Type {
			case "response.created":
				r.ID, r.Model = ev.Response.ID, ev.Response.Model
			case "response.output_item.done":
				done[ev.OutputIndex] = ev.Item
				n = max(n, ev.OutputIndex+1)
			case "response.output_text.annotation.added":
				// Checked against the done item by the decoder; nothing to expect.
			case "response.completed", "response.incomplete":
				id, model := r.ID, r.Model
				r = ev.Response
				r.ID, r.Model = id, model
			}
		}
		for i := range n {
			raws = append(raws, done[i])
		}
	}
	e := expected{id: r.ID, model: r.Model}
	calls := 0
	for _, raw := range raws {
		var it wireItem
		if err := json.Unmarshal(raw, &it); err != nil {
			t.Fatal(err)
		}
		switch it.Type {
		case "message":
			var text string
			var as []jsontext.Value
			for _, c := range it.Content {
				text += c.Text + c.Refusal
				as = append(as, c.Annotations...)
			}
			p := fantasy.TextPart(text)
			for _, a := range as {
				p.Annotations = append(p.Annotations, wantAnnotation(t, a, producer))
			}
			e.parts = append(e.parts, p)
		case "reasoning":
			var sums []string
			for _, s := range it.Summary {
				sums = append(sums, s.Text)
			}
			rs := &fantasy.Reasoning{Text: strings.Join(sums, "\n\n"), ID: it.ID, Producer: producer}
			if it.EncryptedContent != "" {
				rs.Encrypted = []byte(it.EncryptedContent)
			}
			e.parts = append(e.parts, fantasy.Part{Kind: fantasy.PartReasoning, Reasoning: rs})
		case "function_call":
			calls++
			e.parts = append(e.parts, fantasy.ToolCallPart(fantasy.ToolCall{ID: it.CallID, ItemID: it.ID, Name: it.Name, Input: jsontext.Value(it.Arguments)}))
		default:
			e.parts = append(e.parts, fantasy.Part{Kind: fantasy.PartProvider, Provider: &fantasy.ProviderBlock{Producer: producer, Type: it.Type, Data: raw}})
		}
	}
	switch {
	case r.Status == "incomplete" && r.IncompleteDetails != nil && r.IncompleteDetails.Reason == "max_output_tokens":
		e.finish = fantasy.FinishLength
	case r.Status == "completed" && calls > 0:
		e.finish = fantasy.FinishToolCalls
	case r.Status == "completed":
		e.finish = fantasy.FinishStop
	}
	u := r.Usage
	e.usage = fantasy.Usage{InputTokens: u.InputTokens, CacheReadTokens: u.InputTokensDetails.CachedTokens,
		OutputTokens: u.OutputTokens, ReasoningTokens: u.OutputTokensDetails.ReasoningTokens}
	return e
}

// wantAnnotation is a recorded annotation as fantasy.Annotation must
// report it: type, location, URL and title typed, the recorded bytes as
// Raw. Written from the API's shapes, not from the decoder.
func wantAnnotation(t *testing.T, raw jsontext.Value, producer string) fantasy.Annotation {
	t.Helper()
	var a struct {
		Type       string `json:"type"`
		URL        string `json:"url"`
		Title      string `json:"title"`
		StartIndex *int   `json:"start_index"`
		EndIndex   *int   `json:"end_index"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		t.Fatal(err)
	}
	want := fantasy.Annotation{Producer: producer, Type: a.Type, URL: a.URL, Title: a.Title, Start: -1, End: -1, Raw: raw}
	if a.StartIndex != nil {
		want.Start = *a.StartIndex
	}
	if a.EndIndex != nil {
		want.End = *a.EndIndex
	}
	return want
}

func compare(t *testing.T, got *fantasy.Response, want expected) {
	t.Helper()
	if got.Info.ID != want.id || got.Info.Model != want.model {
		t.Errorf("info %q %q, want %q %q", got.Info.ID, got.Info.Model, want.id, want.model)
	}
	if got.Finish != want.finish || got.Finish == fantasy.FinishUnknown {
		t.Errorf("finish %v, want %v", got.Finish, want.finish)
	}
	if got.Usage != want.usage {
		t.Errorf("usage %+v, want %+v", got.Usage, want.usage)
	}
	if len(got.Message.Parts) != len(want.parts) {
		t.Fatalf("got %d parts, want %d:\n%s", len(got.Message.Parts), len(want.parts), mustJSON(got.Message.Parts))
	}
	for i, g := range got.Message.Parts {
		w := want.parts[i]
		if g.Kind == fantasy.PartProvider && w.Kind == fantasy.PartProvider {
			if d := cassette.BodyDiff(g.Provider.Data, w.Provider.Data); len(d) > 0 {
				t.Errorf("part %d data: %v", i, d)
			}
			g.Provider = &fantasy.ProviderBlock{Producer: g.Provider.Producer, Type: g.Provider.Type}
			w.Provider = &fantasy.ProviderBlock{Producer: w.Provider.Producer, Type: w.Provider.Type}
		}
		if !reflect.DeepEqual(g, w) {
			t.Errorf("part %d:\n got %s\nwant %s", i, mustJSON(g), mustJSON(w))
		}
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// recorded is the first request of a cassette.
type recorded struct {
	Model           string `json:"model"`
	MaxOutputTokens int    `json:"max_output_tokens"`
	Input           []struct {
		Role    string         `json:"role"`
		Content jsontext.Value `json:"content"`
	} `json:"input"`
	Tools []struct {
		Type        string         `json:"type"`
		Name        string         `json:"name"`
		Description string         `json:"description"`
		Parameters  jsontext.Value `json:"parameters"`
		Strict      *bool          `json:"strict"`
	} `json:"tools"`
	Reasoning *struct {
		Effort  string `json:"effort"`
		Summary string `json:"summary"`
	} `json:"reasoning"`
	Text *struct {
		Format struct {
			Name   string         `json:"name"`
			Schema jsontext.Value `json:"schema"`
		} `json:"format"`
	} `json:"text"`
}

func toRequest(t *testing.T, body string) (*fantasy.Request, fantasy.Message) {
	var r recorded
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		t.Fatal(err)
	}
	req := &fantasy.Request{Model: r.Model, MaxTokens: r.MaxOutputTokens}
	opts := &Options{}
	var user fantasy.Message
	for _, in := range r.Input {
		switch in.Role {
		case "system", "developer":
			var s string
			if err := json.Unmarshal(in.Content, &s); err != nil {
				t.Fatal(err)
			}
			req.System = []fantasy.Part{fantasy.TextPart(s)}
			opts.SystemRole = in.Role
		case "user":
			var cs []struct {
				Text string `json:"text"`
			}
			if err := json.Unmarshal(in.Content, &cs); err != nil {
				t.Fatal(err)
			}
			user = fantasy.User(cs[0].Text)
		}
	}
	for _, tl := range r.Tools {
		if tl.Type != "function" {
			opts.Tools = append(opts.Tools, Tool{Type: tl.Type})
			continue
		}
		opts.StrictTools = tl.Strict
		req.Tools = append(req.Tools, fantasy.ToolSpec{Name: tl.Name, Description: tl.Description, Schema: tl.Parameters})
	}
	if r.Reasoning != nil {
		efforts := map[string]fantasy.Effort{"low": fantasy.EffortLow, "medium": fantasy.EffortMedium, "high": fantasy.EffortHigh}
		req.Reasoning = &fantasy.ReasoningConfig{Effort: efforts[r.Reasoning.Effort]}
		opts.ReasoningSummary = r.Reasoning.Summary
	}
	if r.Text != nil {
		req.Output = &fantasy.OutputSchema{Name: r.Text.Format.Name, Schema: r.Text.Format.Schema}
	}
	req.Options = []fantasy.Option{opts}
	return req, user
}

// v1Body rewrites a body we sent into v1's shape: v1 replayed assistant
// text as an easy message and dropped reasoning items; we send output
// messages and replay reasoning (checked separately).
func v1Body(t *testing.T, body []byte) (out []byte, reasoning []map[string]any) {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatal(err)
	}
	var input []any
	for _, x := range m["input"].([]any) {
		it := x.(map[string]any)
		switch {
		case it["type"] == "reasoning":
			reasoning = append(reasoning, it)
			continue
		case it["type"] == "message" && it["role"] == "assistant":
			text := it["content"].([]any)[0].(map[string]any)["text"]
			it = map[string]any{"role": "assistant", "content": text}
		}
		input = append(input, it)
	}
	m["input"] = input
	out, _ = json.Marshal(m)
	return out, reasoning
}

func TestCassettes(t *testing.T) {
	var files []string
	for _, pat := range []string{"TestOpenAIResponses*/*/*.json", "TestAzureResponses*/*/*.json", "TestOpenAIWebSearch/*.json"} {
		m, _ := filepath.Glob(filepath.Join("../../testdata/cassettes", pat))
		files = append(files, m...)
	}
	if len(files) != 54 {
		t.Fatalf("found %d cassettes, want 54", len(files))
	}
	for _, f := range files {
		rel, _ := filepath.Rel("../../testdata/cassettes", f)
		t.Run(strings.TrimSuffix(rel, ".json"), func(t *testing.T) { replayCassette(t, f) })
	}
}

type spy struct {
	rt   http.RoundTripper
	urls *[]string
}

func (s spy) RoundTrip(r *http.Request) (*http.Response, error) {
	*s.urls = append(*s.urls, r.URL.String())
	return s.rt.RoundTrip(r)
}

func replayCassette(t *testing.T, path string) {
	is, err := cassette.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	rp := cassette.NewReplayer(is)
	base, _ := strings.CutSuffix(is[0].Request.URL, DefaultPath)
	var urls []string
	c := &Client{Transport: transport.Client{BaseURL: base, HTTP: &http.Client{Transport: spy{rp, &urls}}, Auth: transport.Bearer("test")}}
	stream := is[0].IsStream()
	c.Adapter.Prepare = func(_ context.Context, c *Call) error {
		c.Request.Stream = stream // the non-streaming cassettes exercise the JSON path
		return nil
	}
	req, user := toRequest(t, is[0].Request.Body)
	msgs := []fantasy.Message{user}
	var prev *fantasy.Response
	for turn := range is {
		in := &is[turn]
		req.Messages = msgs
		resp, err := fantasy.Generate(t.Context(), c, req)
		if err != nil {
			t.Fatalf("turn %d: %v", turn, err)
		}
		compare(t, resp, expectFrom(t, in, fantasy.ProducerOf(API, req.Model)))
		if urls[turn] != in.Request.URL {
			t.Errorf("turn %d url %s, recorded %s", turn, urls[turn], in.Request.URL)
		}
		sent, reasoning := v1Body(t, rp.Sent[turn])
		for _, d := range cassette.BodyDiff(sent, []byte(in.Request.Body)) {
			t.Errorf("turn %d body: %s", turn, d)
		}
		checkReasoningReplay(t, prev, reasoning)
		prev = resp
		msgs = append(msgs, resp.Message)
		calls := resp.Message.ToolCalls()
		if turn+1 >= len(is) || len(calls) == 0 {
			continue
		}
		results := outputs(t, is[turn+1].Request.Body)
		tm := fantasy.Message{Role: fantasy.RoleTool}
		for _, call := range calls {
			tm.Parts = append(tm.Parts, fantasy.ToolResultPart(fantasy.ToolResult{CallID: call.ID, Name: call.Name, Parts: []fantasy.Part{fantasy.TextPart(results[call.ID])}}))
		}
		msgs = append(msgs, tm)
	}
}

// checkReasoningReplay checks the reasoning items sent are the previous
// response's reasoning, in order, with id, encrypted content and summary.
func checkReasoningReplay(t *testing.T, prev *fantasy.Response, sent []map[string]any) {
	t.Helper()
	var want []map[string]any
	if prev != nil {
		for _, p := range prev.Message.Parts {
			r := p.Reasoning
			if p.Kind != fantasy.PartReasoning || len(r.Encrypted) == 0 {
				continue
			}
			sum := []any{}
			if r.Text != "" {
				sum = append(sum, map[string]any{"type": "summary_text", "text": r.Text})
			}
			want = append(want, map[string]any{"type": "reasoning", "id": r.ID, "encrypted_content": string(r.Encrypted), "summary": sum})
		}
	}
	if len(sent) != len(want) {
		t.Fatalf("sent %d reasoning items, want %d", len(sent), len(want))
	}
	for i := range want {
		if !reflect.DeepEqual(sent[i], want[i]) {
			t.Errorf("reasoning item %d:\n got %v\nwant %v", i, sent[i], want[i])
		}
	}
}

// outputs maps call ids to the function_call_output text a recorded
// request sent.
func outputs(t *testing.T, body string) map[string]string {
	var r struct {
		Input []struct {
			Type   string `json:"type"`
			CallID string `json:"call_id"`
			Output string `json:"output"`
		} `json:"input"`
	}
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, in := range r.Input {
		if in.Type == "function_call_output" {
			out[in.CallID] = in.Output
		}
	}
	return out
}
