package bedrock

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/agent"
	"charm.land/fantasy/v2/internal/cassette"
	"charm.land/fantasy/v2/transport"
)

const chatCassettes = "../../testdata/cassettes/v2/bedrock-chat/"

var chatModels = [...]string{"openai.gpt-oss-20b-1:0", "qwen.qwen3-32b-v1:0"}

func loadChat(t *testing.T, name string) []cassette.Interaction {
	t.Helper()
	is, err := cassette.Load(chatCassettes + strings.ReplaceAll(name, ":", "_") + ".json")
	if err != nil {
		t.Fatal(err)
	}
	return is
}

// recordedUsage reads the usage chunk the server sent.
func recordedUsage(t *testing.T, body string) fantasy.Usage {
	for line := range strings.SplitSeq(body, "\n") {
		var c struct {
			Usage *struct {
				Prompt     int64 `json:"prompt_tokens"`
				Completion int64 `json:"completion_tokens"`
			} `json:"usage"`
		}
		if p, ok := strings.CutPrefix(line, "data: "); ok && json.Unmarshal([]byte(p), &c) == nil && c.Usage != nil {
			return fantasy.Usage{InputTokens: c.Usage.Prompt, OutputTokens: c.Usage.Completion}
		}
	}
	t.Fatal("no usage chunk")
	return fantasy.Usage{}
}

func TestChatText(t *testing.T) {
	for _, model := range chatModels {
		for _, auth := range []string{"apikey", "sigv4"} {
			t.Run(model+"/"+auth, func(t *testing.T) {
				is := loadChat(t, "TestLiveChatText/"+model)
				sp := &spy{next: cassette.NewReplayer(is)}
				c := NewChatCompletions("us-east-1", transport.Bearer("k"))
				if auth == "sigv4" {
					c.Transport.Auth = fakeSigV4()
				}
				c.Transport.HTTP = &http.Client{Transport: sp}
				r, err := fantasy.Generate(t.Context(), c, &fantasy.Request{
					Model:     model,
					MaxTokens: 512,
					Messages:  []fantasy.Message{fantasy.User("Reply with exactly the word: pineapple")},
				})
				if err != nil {
					t.Fatal(err)
				}
				if !strings.HasSuffix(r.Text(), "pineapple") || r.Finish != fantasy.FinishStop || r.Info.Model != model {
					t.Fatalf("text %q finish %v model %q", r.Text(), r.Finish, r.Info.Model)
				}
				if want := recordedUsage(t, is[0].Response.Body); r.Usage != want {
					t.Errorf("usage %+v, want %+v", r.Usage, want)
				}
				req, wire := sp.reqs[0], sp.wire[0]
				if req.URL.String() != "https://bedrock-runtime.us-east-1.amazonaws.com/openai/v1/chat/completions" {
					t.Errorf("url %s", req.URL)
				}
				if !jsonEqual(wire, []byte(is[0].Request.Body)) {
					t.Errorf("body %s\nwant %s", wire, is[0].Request.Body)
				}
				if auth == "sigv4" {
					checkSigned(t, req, wire)
				} else if req.Header.Get("Authorization") != "Bearer k" {
					t.Errorf("auth %q", req.Header.Get("Authorization"))
				}
			})
		}
	}
}

type addIn struct {
	A int `json:"a"`
	B int `json:"b"`
}

// TestChatTools replays an agent tool loop: qwen splits the first tool
// call delta into two entries with one index, and gpt-oss sends its
// <reasoning> inline before the call; both must assemble one call.
func TestChatTools(t *testing.T) {
	for _, model := range chatModels {
		t.Run(model, func(t *testing.T) {
			is := loadChat(t, "TestLiveChatTools/"+model)
			sp := &spy{next: cassette.NewReplayer(is)}
			c := NewChatCompletions("us-east-1", transport.Bearer("k"))
			c.Transport.HTTP = &http.Client{Transport: sp}
			var got []addIn
			add := agent.NewTool("add", "Add two integers.", func(_ context.Context, in addIn) (string, error) {
				got = append(got, in)
				return strconv.Itoa(in.A + in.B), nil
			})
			a := &agent.Agent{
				Model: c,
				Request: fantasy.Request{
					Model:     model,
					MaxTokens: 1024,
					System:    []fantasy.Part{fantasy.TextPart("Always use the add tool for arithmetic. Answer with just the number.")},
				},
				Tools: []agent.Tool{add},
			}
			s := &agent.State{Messages: []fantasy.Message{fantasy.User("What is 19 + 23?")}}
			for _, err := range a.Run(t.Context(), s) {
				if err != nil {
					t.Fatal(err)
				}
			}
			if len(got) != 1 || got[0] != (addIn{19, 23}) {
				t.Fatalf("tool calls %+v", got)
			}
			if txt := s.Messages[len(s.Messages)-1].Text(); txt != "42" {
				t.Fatalf("answer %q", txt)
			}
			for i := range is {
				if !jsonEqual(sp.wire[i], []byte(is[i].Request.Body)) {
					t.Errorf("turn %d body %s\nwant %s", i, sp.wire[i], is[i].Request.Body)
				}
			}
		})
	}
}

func TestChatErrors(t *testing.T) {
	for _, tc := range []struct {
		name   string
		kind   fantasy.ErrorKind
		status int
		code   string
	}{
		{"unknown_model", fantasy.ErrInvalidRequest, 400, "validation_error"},
		{"converse-only_model", fantasy.ErrNotFound, 404, "model_not_found"},
		{"bad_key", fantasy.ErrAuth, 401, "access_denied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			is := loadChat(t, "TestLiveChatErrors/"+tc.name)
			c := NewChatCompletions("us-east-1", transport.Bearer("k"))
			c.Transport.HTTP = &http.Client{Transport: cassette.NewReplayer(is)}
			var model struct {
				Model string `json:"model"`
			}
			json.Unmarshal([]byte(is[0].Request.Body), &model)
			_, err := fantasy.Generate(t.Context(), c, &fantasy.Request{Model: model.Model, MaxTokens: 16, Messages: []fantasy.Message{fantasy.User("hi")}})
			fe, ok := err.(*fantasy.Error)
			if !ok || fe.Kind != tc.kind || fe.Status != tc.status || fe.Code != tc.code || fe.RequestID == "" || fe.Message == "" {
				t.Fatalf("err %#v", err)
			}
		})
	}
}

func TestNewChatRegion(t *testing.T) {
	t.Setenv("AWS_REGION", "eu-central-1")
	if got := NewChatCompletions("", nil).Transport.BaseURL; got != "https://bedrock-runtime.eu-central-1.amazonaws.com/openai/v1" {
		t.Fatal(got)
	}
	if got := NewChatCompletions("us-west-2", nil).Transport.BaseURL; got != "https://bedrock-runtime.us-west-2.amazonaws.com/openai/v1" {
		t.Fatal(got)
	}
}
