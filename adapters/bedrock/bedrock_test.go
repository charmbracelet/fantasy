package bedrock

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/messages"
	"charm.land/fantasy/v2/internal/cassette"
	"charm.land/fantasy/v2/transport"
)

// want is a recorded reply, folded from the golden events (decoded by an
// independent Python decoder) or the recorded JSON body.
type want struct {
	id, model, stop string
	parts           []fantasy.Part
	usage           fantasy.Usage
}

type wireEvent struct {
	Type         string            `json:"type"`
	Index        int               `json:"index"`
	Message      messages.Response `json:"message"`
	ContentBlock struct {
		Type  string         `json:"type"`
		Text  string         `json:"text"`
		ID    string         `json:"id"`
		Name  string         `json:"name"`
		Input jsontext.Value `json:"input"`
	} `json:"content_block"`
	Delta struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		PartialJSON string `json:"partial_json"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"`
	Usage messages.Usage `json:"usage"`
}

func usageOf(u messages.Usage, out int64) fantasy.Usage {
	return fantasy.Usage{
		InputTokens:      u.InputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens,
		CacheReadTokens:  u.CacheReadInputTokens,
		CacheWriteTokens: u.CacheCreationInputTokens,
		OutputTokens:     out,
	}
}

func wantFromEvents(t *testing.T, golden string) want {
	f, err := os.Open(golden)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var w want
	var in messages.Usage
	var texts []*strings.Builder
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var e wireEvent
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			t.Fatal(err)
		}
		switch e.Type {
		case "message_start":
			w.id, w.model, in = e.Message.ID, e.Message.Model, e.Message.Usage
		case "content_block_start":
			cb := e.ContentBlock
			switch cb.Type {
			case "text":
				w.parts = append(w.parts, fantasy.TextPart(cb.Text))
			case "tool_use":
				w.parts = append(w.parts, fantasy.ToolCallPart(fantasy.ToolCall{ID: cb.ID, Name: cb.Name}))
			default:
				t.Fatalf("unexpected block %s", cb.Type)
			}
			texts = append(texts, &strings.Builder{})
		case "content_block_delta":
			texts[e.Index].WriteString(e.Delta.Text + e.Delta.PartialJSON)
		case "message_delta":
			w.stop = e.Delta.StopReason
			w.usage = usageOf(in, e.Usage.OutputTokens)
		}
	}
	for i := range w.parts {
		p := &w.parts[i]
		if p.Kind == fantasy.PartText {
			p.Text += texts[i].String()
		} else {
			p.ToolCall.Input = jsontext.Value(texts[i].String())
		}
	}
	return w
}

func wantFromJSON(t *testing.T, body []byte) want {
	var r messages.Response
	if err := json.Unmarshal(body, &r); err != nil {
		t.Fatal(err)
	}
	w := want{id: r.ID, model: r.Model, stop: r.StopReason, usage: usageOf(r.Usage, r.Usage.OutputTokens)}
	for _, b := range r.Content {
		switch b.Type {
		case "text":
			w.parts = append(w.parts, fantasy.TextPart(b.Text))
		case "tool_use":
			w.parts = append(w.parts, fantasy.ToolCallPart(fantasy.ToolCall{ID: b.ID, Name: b.Name, Input: b.Input}))
		default:
			t.Fatalf("unexpected block %s", b.Type)
		}
	}
	return w
}

func jsonEqual(a, b []byte) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return bytes.Equal(a, b)
	}
	return reflect.DeepEqual(x, y)
}

func compare(t *testing.T, got *fantasy.Response, w want) {
	t.Helper()
	if got.Info.ID != w.id || got.Info.Model != w.model {
		t.Errorf("info %q %q, want %q %q", got.Info.ID, got.Info.Model, w.id, w.model)
	}
	if got.Finish != finishOf[w.stop] || got.Finish == fantasy.FinishUnknown {
		t.Errorf("finish %v, want %s", got.Finish, w.stop)
	}
	if got.Usage != w.usage {
		t.Errorf("usage %+v, want %+v", got.Usage, w.usage)
	}
	if len(got.Message.Parts) != len(w.parts) {
		t.Fatalf("%d parts, want %d", len(got.Message.Parts), len(w.parts))
	}
	for i, g := range got.Message.Parts {
		p := w.parts[i]
		if g.Kind != p.Kind {
			t.Fatalf("part %d kind %v, want %v", i, g.Kind, p.Kind)
		}
		switch g.Kind {
		case fantasy.PartText:
			if g.Text != p.Text {
				t.Errorf("part %d text %q, want %q", i, g.Text, p.Text)
			}
		case fantasy.PartToolCall:
			if g.ToolCall.ID != p.ToolCall.ID || g.ToolCall.Name != p.ToolCall.Name || !jsonEqual(g.ToolCall.Input, p.ToolCall.Input) {
				t.Errorf("part %d call %+v, want %+v", i, *g.ToolCall, *p.ToolCall)
			}
		}
	}
}

// recordedRequest is the part of a v1 request body needed to rebuild it.
type recordedRequest struct {
	MaxTokens int `json:"max_tokens"`
	System    []struct {
		Text string `json:"text"`
	} `json:"system"`
	Messages []struct {
		Role    string `json:"role"`
		Content []struct {
			Type    string `json:"type"`
			Text    string `json:"text"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"content"`
	} `json:"messages"`
	Tools []struct {
		Name        string         `json:"name"`
		Description string         `json:"description"`
		InputSchema jsontext.Value `json:"input_schema"`
	} `json:"tools"`
}

func parseRecorded(t *testing.T, body string) recordedRequest {
	var r recordedRequest
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

// spy records what reaches the wire and checks that the Authorizer saw
// exactly those bytes.
type spy struct {
	next http.RoundTripper
	mu   sync.Mutex
	reqs []*http.Request
	wire [][]byte // body bytes as sent
}

func (s *spy) RoundTrip(r *http.Request) (*http.Response, error) {
	b, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	r.Body.Close()
	s.mu.Lock()
	s.reqs = append(s.reqs, r)
	s.wire = append(s.wire, b)
	s.mu.Unlock()
	r.Body = io.NopCloser(bytes.NewReader(b))
	return s.next.RoundTrip(r)
}

// plain returns the JSON body of a sent request, gunzipping if needed.
func plain(t *testing.T, r *http.Request, b []byte) []byte {
	t.Helper()
	if r.Header.Get("Content-Encoding") != "gzip" {
		return b
	}
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// fakeSigV4 stands in for awsauth: it hashes the body it is given into a
// header, so the transport can check the signed bytes are the sent bytes.
func fakeSigV4() transport.Authorizer {
	return transport.AuthFunc(func(_ context.Context, req *http.Request, body []byte) error {
		sum := sha256.Sum256(body)
		req.Header.Set("X-Amz-Content-Sha256", hex.EncodeToString(sum[:]))
		req.Header.Set("Authorization", "AWS4-HMAC-SHA256 fake")
		return nil
	})
}

func checkSigned(t *testing.T, r *http.Request, wire []byte) {
	t.Helper()
	sum := sha256.Sum256(wire)
	if got := r.Header.Get("X-Amz-Content-Sha256"); got != hex.EncodeToString(sum[:]) {
		t.Errorf("signed %s, sent sha256 %x (%d bytes)", got, sum, len(wire))
	}
}

func goldenFor(cassettePath string, turn int) string {
	rel, _ := filepath.Rel("../../testdata/cassettes", cassettePath)
	rel = strings.TrimSuffix(strings.ReplaceAll(rel, "bedrock-anthropic-", ""), ".json")
	return fmt.Sprintf("testdata/%s_%d", strings.ReplaceAll(rel, string(filepath.Separator), "_"), turn)
}

func TestCassettes(t *testing.T) {
	files, _ := filepath.Glob("../../testdata/cassettes/TestBedrock*/*.json")
	nested, _ := filepath.Glob("../../testdata/cassettes/TestBedrock*/*/*.json")
	files = append(files, nested...)
	if len(files) != 14 {
		t.Fatalf("found %d cassettes, want 14", len(files))
	}
	for _, f := range files {
		name, _ := filepath.Rel("../../testdata/cassettes", f)
		for _, auth := range []string{"apikey", "sigv4", "sigv4+gzip"} {
			t.Run(name+"/"+auth, func(t *testing.T) { replay(t, f, auth) })
		}
	}
}

func replay(t *testing.T, path, auth string) {
	is, err := cassette.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	sp := &spy{next: cassette.NewReplayer(is)}
	c := NewMessages("us-east-1", transport.Bearer("bedrock-key"))
	c.Transport.HTTP = &http.Client{Transport: sp}
	if auth != "apikey" {
		c.Transport.Auth = fakeSigV4()
	}
	if auth == "sigv4+gzip" {
		c.Transport.Compress = &transport.Gzip{}
	}
	stream := is[0].IsStream()
	c.Adapter.Prepare = func(ctx context.Context, call *messages.Call) error {
		call.Request.Stream = stream // non-streaming cassettes exercise /invoke
		return prepare(ctx, call)
	}

	u, err := url.Parse(is[0].Request.URL)
	if err != nil {
		t.Fatal(err)
	}
	model, err := url.PathUnescape(strings.Split(u.EscapedPath(), "/")[2])
	if err != nil {
		t.Fatal(err)
	}
	first := parseRecorded(t, is[0].Request.Body)
	req := &fantasy.Request{Model: model, MaxTokens: first.MaxTokens}
	for _, s := range first.System {
		req.System = append(req.System, fantasy.TextPart(s.Text))
	}
	for _, tl := range first.Tools {
		req.Tools = append(req.Tools, fantasy.ToolSpec{Name: tl.Name, Description: tl.Description, Schema: tl.InputSchema})
	}
	msgs := []fantasy.Message{fantasy.User(first.Messages[0].Content[0].Text)}

	for turn := range is {
		in := &is[turn]
		req.Messages = msgs
		resp, err := fantasy.Generate(t.Context(), c, req)
		if err != nil {
			t.Fatalf("turn %d: %v", turn, err)
		}
		if stream {
			golden := goldenFor(path, turn)
			raw, err := os.ReadFile(golden + ".eventstream")
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(in.ResponseBody(), raw) {
				t.Fatalf("cassette body differs from %s.eventstream", golden)
			}
			compare(t, resp, wantFromEvents(t, golden+".jsonl"))
		} else {
			compare(t, resp, wantFromJSON(t, in.ResponseBody()))
		}

		r, wire := sp.reqs[turn], sp.wire[turn]
		if r.URL.String() != in.Request.URL {
			t.Errorf("url %s, want %s", r.URL, in.Request.URL)
		}
		if body := plain(t, r, wire); !jsonEqual(body, []byte(in.Request.Body)) {
			t.Errorf("turn %d body\n got %s\nwant %s", turn, body, in.Request.Body)
		}
		if r.Header.Get("Anthropic-Version") != "" || r.Header.Get("Anthropic-Beta") != "" {
			t.Errorf("anthropic headers sent: %v", r.Header)
		}
		switch auth {
		case "apikey":
			if r.Header.Get("Authorization") != "Bearer bedrock-key" {
				t.Errorf("auth %q", r.Header.Get("Authorization"))
			}
		default:
			checkSigned(t, r, wire)
		}

		msgs = append(msgs, resp.Message)
		if turn+1 >= len(is) {
			continue
		}
		next := parseRecorded(t, is[turn+1].Request.Body)
		last := next.Messages[len(next.Messages)-1]
		calls := resp.Message.ToolCalls()
		if len(calls) == 0 {
			msgs = append(msgs, fantasy.User(last.Content[0].Text))
			continue
		}
		tm := fantasy.Message{Role: fantasy.RoleTool}
		for i, call := range calls {
			tm.Parts = append(tm.Parts, fantasy.ToolResultPart(fantasy.ToolResult{CallID: call.ID, Name: call.Name, Parts: []fantasy.Part{fantasy.TextPart(last.Content[i].Content[0].Text)}}))
		}
		msgs = append(msgs, tm)
	}
}

// TestSignedBytesCompressed forces a body over transport.MinCompressSize
// so the Authorizer must see the gzip bytes that go on the wire.
func TestSignedBytesCompressed(t *testing.T) {
	raw, err := os.ReadFile("testdata/TestBedrockBasicAuth_simple_streaming_0.eventstream")
	if err != nil {
		t.Fatal(err)
	}
	sp := &spy{next: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/vnd.amazon.eventstream"}}, Body: io.NopCloser(bytes.NewReader(raw)), Request: r}, nil
	})}
	var signed []byte
	auth := transport.AuthFunc(func(ctx context.Context, req *http.Request, body []byte) error {
		signed = bytes.Clone(body)
		return fakeSigV4().Authorize(ctx, req, body)
	})
	c := NewMessages("eu-west-1", auth)
	c.Transport.HTTP = &http.Client{Transport: sp}
	c.Transport.Compress = &transport.Gzip{}
	req := &fantasy.Request{
		Model:    "eu.anthropic.claude-haiku-4-5-20251001-v1:0",
		System:   []fantasy.Part{fantasy.TextPart(strings.Repeat("You are a helpful assistant. ", 200))},
		Messages: []fantasy.Message{fantasy.User("Say hi in Portuguese")},
		Options:  []fantasy.Option{&messages.Options{Betas: []string{"context-1m-2025-08-07"}}},
	}
	resp, err := fantasy.Generate(t.Context(), c, req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text() == "" {
		t.Fatal("no text")
	}
	r, wire := sp.reqs[0], sp.wire[0]
	if r.Header.Get("Content-Encoding") != "gzip" || !bytes.Equal(signed, wire) {
		t.Fatalf("encoding %q, signed %d bytes, sent %d", r.Header.Get("Content-Encoding"), len(signed), len(wire))
	}
	checkSigned(t, r, wire)
	if r.URL.String() != "https://bedrock-runtime.eu-west-1.amazonaws.com/model/eu.anthropic.claude-haiku-4-5-20251001-v1%3A0/invoke-with-response-stream" {
		t.Errorf("url %s", r.URL)
	}
	var body map[string]any
	if err := json.Unmarshal(plain(t, r, wire), &body); err != nil {
		t.Fatal(err)
	}
	if body["anthropic_version"] != anthropicVersion || body["model"] != nil || body["stream"] != nil ||
		!reflect.DeepEqual(body["anthropic_beta"], []any{"context-1m-2025-08-07"}) {
		t.Errorf("body %v", body)
	}
	if r.Header.Get("Anthropic-Beta") != "" || r.Header.Get("Anthropic-Version") != "" {
		t.Errorf("headers %v", r.Header)
	}
}

func TestClientWideHeaders(t *testing.T) {
	raw, err := os.ReadFile("testdata/TestBedrockBasicAuth_simple_streaming_0.eventstream")
	if err != nil {
		t.Fatal(err)
	}
	sp := &spy{next: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/vnd.amazon.eventstream"}}, Body: io.NopCloser(bytes.NewReader(raw)), Request: r}, nil
	})}
	c := NewMessages("us-east-1", transport.Bearer("k"))
	c.Transport.HTTP = &http.Client{Transport: sp}
	c.Transport.Header = http.Header{"Anthropic-Beta": {"client-beta"}, "Anthropic-Version": {"2099-01-01"}, "X-App": {"a"}}
	req := &fantasy.Request{
		Model:    "us.anthropic.claude-haiku-4-5-20251001-v1:0",
		Messages: []fantasy.Message{fantasy.User("hi")},
		Options:  []fantasy.Option{&messages.Options{Betas: []string{"option-beta"}}},
	}
	if _, err := fantasy.Generate(t.Context(), c, req); err != nil {
		t.Fatal(err)
	}
	r := sp.reqs[0]
	if r.Header.Get("Anthropic-Beta") != "" || r.Header.Get("Anthropic-Version") != "" || r.Header.Get("X-App") != "a" {
		t.Errorf("headers %v", r.Header)
	}
	var body map[string]any
	if err := json.Unmarshal(sp.wire[0], &body); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(body["anthropic_beta"], []any{"client-beta", "option-beta"}) || body["anthropic_version"] != anthropicVersion {
		t.Errorf("body %v", body)
	}
}

// prepareCall runs prepare on w and h as the client would and returns the
// path it chose.
func prepareCall(w *messages.Request, h http.Header) (string, error) {
	c := &messages.Call{Request: w, Header: h, Path: messages.DefaultPath}
	err := prepare(context.Background(), c)
	return c.Path, err
}

// finishOf maps the stop reasons the cassettes hold, written out here so
// expectations do not come from the code under test.
var finishOf = map[string]fantasy.FinishReason{
	"end_turn":      fantasy.FinishStop,
	"stop_sequence": fantasy.FinishStop,
	"max_tokens":    fantasy.FinishLength,
	"tool_use":      fantasy.FinishToolCalls,
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPrepare(t *testing.T) {
	w := &messages.Request{
		Model:      "anthropic.claude-3-haiku-20240307-v1:0",
		Stream:     true,
		ToolChoice: &messages.ToolChoice{Type: "auto", DisableParallelToolUse: true},
		Extra:      map[string]jsontext.Value{"anthropic_beta": jsontext.Value(`["a"]`), "anthropic_version": jsontext.Value(`"custom"`)},
	}
	orig := w.Extra
	h := http.Header{"Anthropic-Version": {"2023-06-01"}, "Anthropic-Beta": {"b, a", "c"}, "User-Agent": {"x"}}
	path, err := prepareCall(w, h)
	if err != nil {
		t.Fatal(err)
	}
	if path != "/model/anthropic.claude-3-haiku-20240307-v1%3A0/invoke-with-response-stream" || w.Model != "" || w.Stream {
		t.Fatalf("path %s model %q stream %v", path, w.Model, w.Stream)
	}
	if w.ToolChoice.DisableParallelToolUse || w.ToolChoice.Type != "auto" {
		t.Fatalf("tool choice %+v", *w.ToolChoice)
	}
	if string(w.Extra["anthropic_version"]) != `"custom"` || string(w.Extra["anthropic_beta"]) != `["a","b","c"]` {
		t.Fatalf("extra %s %s", w.Extra["anthropic_version"], w.Extra["anthropic_beta"])
	}
	if string(orig["anthropic_beta"]) != `["a"]` {
		t.Fatal("Prepare mutated the caller's Extra map")
	}
	if len(h) != 1 || h.Get("User-Agent") != "x" {
		t.Fatalf("header %v", h)
	}

	w = &messages.Request{Model: "arn:aws:bedrock:us-east-1:1:application-inference-profile/abc"}
	if path, _ = prepareCall(w, http.Header{}); path != "/model/arn%3Aaws%3Abedrock%3Aus-east-1%3A1%3Aapplication-inference-profile%2Fabc/invoke" {
		t.Fatal(path)
	}
	if string(w.Extra["anthropic_version"]) != `"`+anthropicVersion+`"` || w.Extra["anthropic_beta"] != nil {
		t.Fatalf("extra %v", w.Extra)
	}
	if _, err := prepareCall(&messages.Request{}, http.Header{}); fantasy.KindOf(err) != fantasy.ErrInvalidRequest || fantasy.KindOf(err) == fantasy.ErrInvalidRequest && err.(*fantasy.Error).API != messages.API {
		t.Fatal(err)
	}
	w = &messages.Request{Model: "m", Extra: map[string]jsontext.Value{"anthropic_beta": jsontext.Value(`"x"`)}}
	if _, err := prepareCall(w, http.Header{"Anthropic-Beta": {"y"}}); fantasy.KindOf(err) != fantasy.ErrInvalidRequest {
		t.Fatal(err)
	}
}

// TestDisableParallelToolUse checks the option end to end: the wire never
// carries it on Bedrock, as in v1.
func TestDisableParallelToolUse(t *testing.T) {
	raw, _ := os.ReadFile("testdata/TestBedrockBasicAuth_simple_streaming_0.eventstream")
	sp := &spy{next: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/vnd.amazon.eventstream"}}, Body: io.NopCloser(bytes.NewReader(raw)), Request: r}, nil
	})}
	c := NewMessages("", transport.Bearer("k"))
	c.Transport.HTTP = &http.Client{Transport: sp}
	_, err := fantasy.Generate(t.Context(), c, &fantasy.Request{
		Model:    "us.anthropic.claude-haiku-4-5-20251001-v1:0",
		Messages: []fantasy.Message{fantasy.User("hi")},
		Tools:    []fantasy.ToolSpec{{Name: "t", Schema: jsontext.Value(`{"type":"object"}`)}},
		Options:  []fantasy.Option{&messages.Options{ParallelToolCalls: new(false)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sp.wire[0], []byte("disable_parallel_tool_use")) || !bytes.Contains(sp.wire[0], []byte(`"tool_choice":{"type":"auto"}`)) {
		t.Fatalf("body %s", sp.wire[0])
	}
}

func TestErrors(t *testing.T) {
	stream := append(chunkFrame(`{"type":"message_start","message":{"id":"m","model":"claude","usage":{"input_tokens":1}}}`),
		chunkFrame(`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)...)
	stream = append(stream, chunkFrame(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Ol"}}`)...)
	stream = append(stream, exceptionFrame("throttlingException", `{"message":"Too many tokens, please wait before trying again."}`)...)
	tests := []struct {
		name    string
		status  int
		header  http.Header
		body    []byte
		kind    fantasy.ErrorKind
		code    string
		events  int // events before the error
		message string
	}{
		{"access denied", 403, http.Header{"X-Amzn-Errortype": {"AccessDeniedException:http://internal.amazon.com/coral/com.amazon.bedrock/"}, "Content-Type": {"application/json"}},
			[]byte(`{"message":"You don't have access to the model with the specified model ID."}`), fantasy.ErrAuth, "AccessDeniedException", 0, "You don't have access to the model with the specified model ID."},
		{"bad api key", 403, http.Header{"Content-Type": {"application/json"}}, []byte(`{"Message":"Invalid API Key format: Must start with pre-defined prefix"}`),
			fantasy.ErrAuth, "", 0, "Invalid API Key format: Must start with pre-defined prefix"},
		{"too long", 400, http.Header{"X-Amzn-Errortype": {"ValidationException"}}, []byte(`{"message":"prompt is too long: 250000 tokens > 200000 maximum"}`),
			fantasy.ErrContextOverflow, "ValidationException", 0, "prompt is too long: 250000 tokens > 200000 maximum"},
		{"unknown model", 404, http.Header{"X-Amzn-Errortype": {"ResourceNotFoundException"}}, []byte(`{"message":"Model not found"}`),
			fantasy.ErrNotFound, "ResourceNotFoundException", 0, "Model not found"},
		{"mid-stream throttle", 200, http.Header{"Content-Type": {"application/vnd.amazon.eventstream"}}, stream,
			fantasy.ErrRateLimit, "throttlingException", 4, "Too many tokens, please wait before trying again."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := NewMessages("us-east-1", transport.Bearer("k"))
			c.Transport.HTTP = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				h := tt.header.Clone()
				h.Set("X-Amzn-Requestid", "rid")
				return &http.Response{StatusCode: tt.status, Header: h, Body: io.NopCloser(bytes.NewReader(tt.body)), Request: r}, nil
			})}
			n := 0
			var err error
			for ev, e := range c.Stream(t.Context(), &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}}) {
				if e != nil {
					err = e
					if ev.Kind != 0 {
						t.Errorf("error carried event %v", ev.Kind)
					}
					break
				}
				n++
			}
			fe, ok := errors.AsType[*fantasy.Error](err)
			if !ok {
				t.Fatalf("err %T %v", err, err)
			}
			if fe.Kind != tt.kind || fe.Code != tt.code || fe.Message != tt.message || fe.API != messages.API || n != tt.events {
				t.Fatalf("got kind %v code %q msg %q api %q after %d events", fe.Kind, fe.Code, fe.Message, fe.API, n)
			}
			if tt.status != 200 && fe.Status != tt.status || fe.RequestID != "rid" || fe.Header.Get("X-Amzn-Requestid") != "rid" {
				t.Fatalf("status %d rid %q header %v", fe.Status, fe.RequestID, fe.Header)
			}
		})
	}
}
