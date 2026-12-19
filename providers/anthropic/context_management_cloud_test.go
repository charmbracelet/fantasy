package anthropic

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream"
	"github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream/eventstreamapi"
	"github.com/stretchr/testify/require"
)

// Bedrock and Vertex reach Claude through this provider. On the way out,
// the SDK's middleware for each cloud rewrites the request. It sets a new
// path and takes the model out of the body. On Bedrock it also moves the
// beta flags from the header into the body. These tests send context
// management through each cloud to a fake server. They check that the
// context management arrives whole. They check that replies come back the
// same way they do from the Messages API. They can't show that AWS or
// Google accept the request. Only a live call can.

const (
	bedrockTestModel  = "anthropic.claude-sonnet-4-5-20250929-v1:0"
	vertexTestModel   = "claude-sonnet-4-5@20250929"
	vertexTestProject = "test-project"
	vertexTestRegion  = "us-east5"
)

// cloudRequest is what a fake cloud saw of one request.
type cloudRequest struct {
	path   string
	query  string
	header http.Header
	body   map[string]any
}

// cloud is one way of reaching Claude through this provider.
type cloud struct {
	// model is a language model whose requests reach server.
	model func(t *testing.T, server *httptest.Server) fantasy.LanguageModel
	// path is where a messages request lands, streamed or not.
	path func(stream bool) string
	// version is the anthropic_version this cloud's middleware puts in the
	// body. The cloud requires it.
	version string
	// betas are the beta flags a request carried, from wherever this cloud
	// puts them. The check fails when a flag is in a place this cloud
	// doesn't use.
	betas func(call cloudRequest) ([]string, error)
	// stream writes payloads to w as this cloud streams a reply.
	stream func(w http.ResponseWriter, payloads []map[string]any) error
}

var clouds = map[string]cloud{
	"bedrock": {
		model: func(t *testing.T, server *httptest.Server) fantasy.LanguageModel {
			t.Helper()
			// With an API key the SDK sends a bearer token, so AWS credentials
			// aren't needed.
			provider, err := New(WithBedrock(), WithAPIKey("test-api-key"), WithBaseURL(server.URL))
			require.NoError(t, err)
			model, err := provider.LanguageModel(context.Background(), bedrockTestModel)
			require.NoError(t, err)
			return model
		},
		path: func(stream bool) string {
			if stream {
				return "/model/" + bedrockTestModel + "/invoke-with-response-stream"
			}
			return "/model/" + bedrockTestModel + "/invoke"
		},
		betas: func(call cloudRequest) ([]string, error) {
			if h := call.header.Values("Anthropic-Beta"); len(h) > 0 {
				return nil, fmt.Errorf("beta flags go in the body on Bedrock, so the header must be empty; it has %v", h)
			}
			var betas []string
			list, _ := call.body["anthropic_beta"].([]any)
			for _, b := range list {
				s, ok := b.(string)
				if !ok {
					return nil, fmt.Errorf("anthropic_beta holds %v, not a flag", b)
				}
				betas = append(betas, s)
			}
			return betas, nil
		},
		version: "bedrock-2023-05-31",
		stream:  bedrockStream,
	},
	"vertex": {
		model: func(t *testing.T, server *httptest.Server) fantasy.LanguageModel {
			t.Helper()
			// Vertex sets Google's address itself and ignores a base URL. So the fake
			// server is reached through the HTTP client instead. WithSkipAuth sends a
			// dummy token, so Google credentials aren't looked up.
			target, err := url.Parse(server.URL)
			require.NoError(t, err)
			provider, err := New(
				WithVertex(vertexTestProject, vertexTestRegion),
				WithSkipAuth(true),
				WithHTTPClient(&http.Client{Transport: toServer{host: target.Host}}),
			)
			require.NoError(t, err)
			model, err := provider.LanguageModel(context.Background(), vertexTestModel)
			require.NoError(t, err)
			return model
		},
		path: func(stream bool) string {
			method := "rawPredict"
			if stream {
				method = "streamRawPredict"
			}
			return "/v1/projects/" + vertexTestProject + "/locations/" + vertexTestRegion +
				"/publishers/anthropic/models/" + vertexTestModel + ":" + method
		},
		betas: func(call cloudRequest) ([]string, error) {
			if b, ok := call.body["anthropic_beta"]; ok {
				return nil, fmt.Errorf("beta flags go in a header on Vertex, so the body must have none; it has %v", b)
			}
			return call.header.Values("Anthropic-Beta"), nil
		},
		version: "vertex-2023-10-16",
		stream:  vertexStream,
	},
}

// toServer sends every request to host over plain HTTP. It ignores the
// address the request was made for.
type toServer struct{ host string }

func (s toServer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Scheme = "http"
	r.URL.Host = s.host
	r.Host = s.host
	return http.DefaultTransport.RoundTrip(r)
}

// bedrockStream sends payloads as Bedrock streams them. It uses AWS event
// stream frames. Each frame is a chunk event. Its bytes are one event's JSON.
func bedrockStream(w http.ResponseWriter, payloads []map[string]any) error {
	w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
	w.WriteHeader(http.StatusOK)
	encoder := eventstream.NewEncoder()
	for _, payload := range payloads {
		data, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		chunk, err := json.Marshal(map[string]string{"bytes": base64.StdEncoding.EncodeToString(data)})
		if err != nil {
			return err
		}
		message := eventstream.Message{Payload: chunk}
		message.Headers.Set(eventstreamapi.MessageTypeHeader, eventstream.StringValue(eventstreamapi.EventMessageType))
		message.Headers.Set(eventstreamapi.EventTypeHeader, eventstream.StringValue("chunk"))
		if err := encoder.Encode(w, message); err != nil {
			return err
		}
	}
	return nil
}

// vertexStream sends payloads as Vertex streams them. It uses server-sent
// events. This is the same format as the Messages API.
func vertexStream(w http.ResponseWriter, payloads []map[string]any) error {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	for _, chunk := range events(payloads...) {
		if _, err := w.Write([]byte(chunk)); err != nil {
			return err
		}
	}
	return nil
}

// newCloudServer answers like c. It answers with reply as JSON, or with
// payloads streamed when payloads isn't empty. The nil reply is a plain
// text answer. The server hands back each request it saw.
func newCloudServer(c cloud, reply map[string]any, payloads []map[string]any) (*httptest.Server, <-chan cloudRequest) {
	if reply == nil {
		reply = mockAnthropicGenerateResponse()
	}
	calls := make(chan cloudRequest, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&body)
		}
		calls <- cloudRequest{path: r.URL.Path, query: r.URL.RawQuery, header: r.Header.Clone(), body: body}
		if len(payloads) == 0 {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(reply)
			return
		}
		if err := c.stream(w, payloads); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	}))
	return server, calls
}

func awaitCloud(t *testing.T, calls <-chan cloudRequest) cloudRequest {
	t.Helper()
	select {
	case call := <-calls:
		return call
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for the cloud's request")
		return cloudRequest{}
	}
}

// plainStream is a streamed reply without content. Tests that only look
// at the request use it.
func plainStream() []map[string]any {
	return replyEvents(messageDelta("end_turn", nil))
}

// send makes one request through model, streamed or not. It reads the
// whole reply.
func send(t *testing.T, model fantasy.LanguageModel, stream bool, c fantasy.Call) {
	t.Helper()
	if !stream {
		_, err := model.Generate(context.Background(), c)
		require.NoError(t, err)
		return
	}
	parts, err := model.Stream(context.Background(), c)
	require.NoError(t, err)
	parts(func(part fantasy.StreamPart) bool {
		require.NotEqual(t, fantasy.StreamPartTypeError, part.Type, "stream error: %v", part.Error)
		return true
	})
}

func TestClouds_SendContextManagement(t *testing.T) {
	t.Parallel()

	for name, c := range clouds {
		for _, stream := range []bool{false, true} {
			testName := name
			if stream {
				testName += " streamed"
			}
			t.Run(testName, func(t *testing.T) {
				t.Parallel()
				var payloads []map[string]any
				if stream {
					payloads = plainStream()
				}
				server, calls := newCloudServer(c, nil, payloads)
				defer server.Close()

				send(t, c.model(t, server), stream, fantasy.Call{
					Prompt:          testPrompt(),
					ProviderOptions: NewProviderOptions(&ProviderOptions{ContextManagement: bothEdits()}),
				})
				sent := awaitCloud(t, calls)
				require.Equal(t, c.path(stream), sent.path)
				require.NotContains(t, sent.body, "model", "the model goes in the path")
				require.Equal(t, c.version, sent.body["anthropic_version"])
				require.Equal(t, bothEditsWire(), sent.body["context_management"])
				betas, err := c.betas(sent)
				require.NoError(t, err)
				require.Contains(t, betas, wantContextManagementBeta)
				require.Contains(t, sent.query, "beta=true")
			})
		}
	}
}

func TestClouds_SendCompaction(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		call fantasy.Call
		beta string
		// check looks at what else the request must carry.
		check func(t *testing.T, sent cloudRequest)
	}{
		"at a threshold": {
			call: fantasy.Call{
				Prompt:          testPrompt(),
				ProviderOptions: NewProviderOptions(&ProviderOptions{ContextManagement: compactionEdit()}),
			},
			beta: "compact-2026-01-12",
			check: func(t *testing.T, sent cloudRequest) {
				edits, _ := sent.body["context_management"].(map[string]any)["edits"].([]any)
				require.Len(t, edits, 1)
				require.Equal(t, "compact_20260112", edits[0].(map[string]any)["type"])
			},
		},
		"on demand": {
			call: fantasy.Call{Prompt: testPrompt(), ProviderOptions: onDemandOptions(nil)},
			beta: "compact-2026-09-04",
			check: func(t *testing.T, sent cloudRequest) {
				require.Equal(t, map[string]any{"type": "summarize"}, sent.body["compaction"])
				require.NotContains(t, sent.body, "context_management")
			},
		},
		"a block carried back": {
			call: fantasy.Call{Prompt: onDemandHistory("compact-2026-09-04")},
			beta: "compact-2026-09-04",
			check: func(t *testing.T, sent cloudRequest) {
				messages, _ := sent.body["messages"].([]any)
				require.NotEmpty(t, messages)
				got, err := json.Marshal(messages[0].(map[string]any)["content"].([]any)[0])
				require.NoError(t, err)
				require.JSONEq(t, onDemandBlock, string(got))
			},
		},
	}
	for name, c := range clouds {
		for testName, tt := range tests {
			t.Run(name+" "+testName, func(t *testing.T) {
				t.Parallel()
				server, calls := newCloudServer(c, nil, nil)
				defer server.Close()

				send(t, c.model(t, server), false, tt.call)
				sent := awaitCloud(t, calls)
				require.Equal(t, c.path(false), sent.path)
				betas, err := c.betas(sent)
				require.NoError(t, err)
				require.Contains(t, betas, tt.beta)
				require.Equal(t, 1, countOf(betas, tt.beta), "the beta is sent once")
				require.Contains(t, sent.query, "beta=true")
				tt.check(t, sent)
			})
		}
	}
}

func TestClouds_ReportAppliedEdits(t *testing.T) {
	t.Parallel()

	for name, c := range clouds {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server, _ := newCloudServer(c, replyWith(map[string]any{"applied_edits": twoEditsApplied}), nil)
			defer server.Close()

			response, err := c.model(t, server).Generate(context.Background(), fantasy.Call{
				Prompt:          testPrompt(),
				ProviderOptions: NewProviderOptions(&ProviderOptions{ContextManagement: bothEdits()}),
			})
			require.NoError(t, err)
			require.Equal(t, twoEditsAppliedMetadata, response.ProviderMetadata[Name])
		})
	}
}

func TestClouds_CompactionReplyBecomesReasoning(t *testing.T) {
	t.Parallel()

	for name, c := range clouds {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server, _ := newCloudServer(c, compactionReply(compactionBlockDocumented, "end_turn"), nil)
			defer server.Close()

			response, err := c.model(t, server).Generate(context.Background(), fantasy.Call{
				Prompt:          testPrompt(),
				ProviderOptions: NewProviderOptions(&ProviderOptions{ContextManagement: compactionEdit()}),
			})
			require.NoError(t, err)
			require.Len(t, response.Content, 2)
			reasoning, ok := fantasy.AsContentType[fantasy.ReasoningContent](response.Content[0])
			require.True(t, ok, "the compaction block is not reasoning content")
			require.Equal(t, compactionSummary, reasoning.Text)
			compaction := GetCompactionMetadata(fantasy.ProviderOptions(reasoning.ProviderMetadata))
			require.NotNil(t, compaction)
			require.JSONEq(t, compactionBlockDocumented, string(compaction.Block))
		})
	}
}

// streamedCompaction reads a streamed reply and keeps what a caller needs
// to carry a compaction block back.
type streamedCompaction struct {
	text       string
	compaction *CompactionMetadata
	finish     fantasy.FinishReason
}

func streamCompaction(t *testing.T, model fantasy.LanguageModel, c fantasy.Call) streamedCompaction {
	t.Helper()
	parts, err := model.Stream(context.Background(), c)
	require.NoError(t, err)
	var got streamedCompaction
	var text strings.Builder
	parts(func(part fantasy.StreamPart) bool {
		switch part.Type {
		case fantasy.StreamPartTypeError:
			t.Errorf("stream error: %v", part.Error)
		case fantasy.StreamPartTypeReasoningDelta:
			text.WriteString(part.Delta)
		case fantasy.StreamPartTypeReasoningEnd:
			got.compaction = GetCompactionMetadata(fantasy.ProviderOptions(part.ProviderMetadata))
		case fantasy.StreamPartTypeFinish:
			got.finish = part.FinishReason
		}
		return true
	})
	got.text = text.String()
	return got
}

func TestClouds_StreamedCompactionBecomesReasoning(t *testing.T) {
	t.Parallel()

	for name, c := range clouds {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			end := messageDelta("end_turn", map[string]any{"applied_edits": []any{}})
			server, _ := newCloudServer(c, nil, replyEvents(end, compactionEvents(true)...))
			defer server.Close()

			got := streamCompaction(t, c.model(t, server), fantasy.Call{
				Prompt:          testPrompt(),
				ProviderOptions: NewProviderOptions(&ProviderOptions{ContextManagement: compactionEdit()}),
			})
			require.Equal(t, compactionSummary, got.text)
			require.NotNil(t, got.compaction)
			require.JSONEq(t, `{"type":"compaction","content":"`+compactionSummary+`","encrypted_content":"opaque-1"}`, string(got.compaction.Block))
			require.Equal(t, fantasy.FinishReasonStop, got.finish)
		})
	}
}

func TestClouds_StreamedCompactionOnDemand(t *testing.T) {
	t.Parallel()

	for name, c := range clouds {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			payloads := replyEvents(messageDelta("compaction", nil),
				onDemandStart(),
				map[string]any{"type": "content_block_stop", "index": 0},
			)
			server, _ := newCloudServer(c, nil, payloads)
			defer server.Close()

			got := streamCompaction(t, c.model(t, server), fantasy.Call{Prompt: testPrompt(), ProviderOptions: onDemandOptions(nil)})
			require.Equal(t, onDemandSummary, got.text)
			require.NotNil(t, got.compaction)
			require.JSONEq(t, onDemandBlock, string(got.compaction.Block))
			require.Equal(t, "compact-2026-09-04", got.compaction.Beta)
			require.Equal(t, fantasy.FinishReasonStop, got.finish)
		})
	}
}

// countOf is how many times flag is in betas.
func countOf(betas []string, flag string) int {
	n := 0
	for _, b := range betas {
		if b == flag {
			n++
		}
	}
	return n
}

// TestCloudBetas_FailWhenTheFlagsAreInTheWrongPlace hands each cloud's
// beta check a request with its flags where that cloud doesn't take them.
// The check must fail. So the request tests can't pass on flags in the
// wrong place.
func TestCloudBetas_FailWhenTheFlagsAreInTheWrongPlace(t *testing.T) {
	t.Parallel()

	inHeader := cloudRequest{header: http.Header{"Anthropic-Beta": {wantContextManagementBeta}}, body: map[string]any{}}
	inBody := cloudRequest{header: http.Header{}, body: map[string]any{"anthropic_beta": []any{wantContextManagementBeta}}}
	notAFlag := cloudRequest{header: http.Header{}, body: map[string]any{"anthropic_beta": []any{float64(1)}}}
	tests := []struct {
		cloud string
		call  cloudRequest
		ok    bool
	}{
		{"bedrock", inBody, true},
		{"bedrock", inHeader, false},
		{"bedrock", notAFlag, false},
		{"vertex", inHeader, true},
		{"vertex", inBody, false},
	}
	for _, tt := range tests {
		betas, err := clouds[tt.cloud].betas(tt.call)
		if tt.ok {
			require.NoError(t, err, tt.cloud)
			require.Equal(t, []string{wantContextManagementBeta}, betas, tt.cloud)
			continue
		}
		require.Error(t, err, "%s with %v and %v", tt.cloud, tt.call.header, tt.call.body)
	}
}
