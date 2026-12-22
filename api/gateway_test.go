package api_test

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/openrouter"
	"charm.land/fantasy/v2/adapters/vercel"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/api/converse"
	"charm.land/fantasy/v2/api/generatecontent"
	"charm.land/fantasy/v2/api/messages"
	"charm.land/fantasy/v2/api/responses"
)

// The five packages' server codecs as one gateway uses them: the same
// shape in each, and a request decoded from one API sent on through
// another.

// encoder is the whole surface of every package's StreamEncoder.
type encoder interface {
	Event(fantasy.Event) error
	Fail(error) error
	Flush() error
}

// codec is one package's server direction, its types erased.
type codec struct {
	decode   func(model string, body string) (*fantasy.Request, error)
	stream   func(w io.Writer, id, model string) encoder
	response func(r *fantasy.Response, id, model string) ([]byte, error)
	fail     func(error) (int, http.Header, []byte)
}

var codecs = map[string]codec{
	"chatcompletions": {
		func(_, body string) (*fantasy.Request, error) {
			d, err := chatcompletions.DecodeRequest([]byte(body))
			if err != nil {
				return nil, err
			}
			return d.Request, nil
		},
		func(w io.Writer, id, model string) encoder {
			return chatcompletions.NewStreamEncoder(w, chatcompletions.EncodeOptions{ID: id, Model: model})
		},
		func(r *fantasy.Response, id, model string) ([]byte, error) {
			return chatcompletions.EncodeResponse(r, chatcompletions.EncodeOptions{ID: id, Model: model})
		},
		chatcompletions.EncodeError,
	},
	"messages": {
		func(_, body string) (*fantasy.Request, error) {
			d, err := messages.DecodeRequest([]byte(body))
			if err != nil {
				return nil, err
			}
			return d.Request, nil
		},
		func(w io.Writer, id, model string) encoder {
			return messages.NewStreamEncoder(w, messages.EncodeOptions{ID: id, Model: model})
		},
		func(r *fantasy.Response, id, model string) ([]byte, error) {
			return messages.EncodeResponse(r, messages.EncodeOptions{ID: id, Model: model})
		},
		messages.EncodeError,
	},
	"responses": {
		func(_, body string) (*fantasy.Request, error) {
			d, err := responses.DecodeRequest([]byte(body))
			if err != nil {
				return nil, err
			}
			return d.Request, nil
		},
		func(w io.Writer, id, model string) encoder {
			return responses.NewStreamEncoder(w, responses.EncodeOptions{ID: id, Model: model})
		},
		func(r *fantasy.Response, id, model string) ([]byte, error) {
			return responses.EncodeResponse(r, responses.EncodeOptions{ID: id, Model: model})
		},
		responses.EncodeError,
	},
	"generatecontent": {
		func(model, body string) (*fantasy.Request, error) {
			d, err := generatecontent.DecodeRequest(model, []byte(body))
			if err != nil {
				return nil, err
			}
			return d.Request, nil
		},
		func(w io.Writer, id, model string) encoder {
			return generatecontent.NewStreamEncoder(w, generatecontent.EncodeOptions{ID: id, Model: model})
		},
		func(r *fantasy.Response, id, model string) ([]byte, error) {
			return generatecontent.EncodeResponse(r, generatecontent.EncodeOptions{ID: id, Model: model})
		},
		generatecontent.EncodeError,
	},
	"converse": {
		func(model, body string) (*fantasy.Request, error) {
			d, err := converse.DecodeRequest(model, []byte(body))
			if err != nil {
				return nil, err
			}
			return d.Request, nil
		},
		func(w io.Writer, id, model string) encoder {
			return converse.NewStreamEncoder(w, converse.EncodeOptions{ID: id, Model: model})
		},
		func(r *fantasy.Response, id, model string) ([]byte, error) {
			return converse.EncodeResponse(r, converse.EncodeOptions{ID: id, Model: model})
		},
		converse.EncodeError,
	},
}

// sent is the body m posts for req, by top-level member.
func sent(t *testing.T, build func(*http.Client) fantasy.Model, req *fantasy.Request) map[string]jsontext.Value {
	t.Helper()
	var body []byte
	hc := &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		body, _ = io.ReadAll(r.Body)
		return &http.Response{StatusCode: 500, Body: io.NopCloser(strings.NewReader(`{}`)), Header: http.Header{}, Request: r}, nil
	})}
	_, err := fantasy.Generate(t.Context(), build(hc), req)
	if body == nil {
		t.Fatalf("nothing was sent: %v", err)
	}
	var m map[string]jsontext.Value
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return m
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestExtraStaysInItsAPI: a member one API does not model rides in that
// API's own Options, so a client request in the Gemini or Converse format
// cannot smuggle model, max_tokens or messages into an upstream that speaks
// another. Sent on in its own format, the member goes through.
func TestExtraStaysInItsAPI(t *testing.T) {
	const smuggled = `"model":"expensive","max_tokens":999999,"max_output_tokens":999999,"input":"x","x_probe":1`
	bodies := map[string]string{
		"chatcompletions": `{"model":"m","messages":[{"role":"user","content":"hi"}],"x_probe":1}`,
		"messages":        `{"model":"m","max_tokens":64,"messages":[{"role":"user","content":"hi"}],"x_probe":1}`,
		"responses":       `{"model":"m","input":"hi","x_probe":1}`,
		"generatecontent": `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"messages":[],` + smuggled + `}`,
		"converse":        `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"contents":[],` + smuggled + `}`,
	}
	for from, body := range bodies {
		for _, to := range apis {
			t.Run(from+" to "+to, func(t *testing.T) {
				req, err := codecs[from].decode("m", body)
				if err != nil {
					t.Fatal(err)
				}
				req.MaxTokens = 64
				got := sent(t, func(hc *http.Client) fantasy.Model { return model(to, "http://x", hc) }, req)
				if _, ok := got["x_probe"]; ok != (from == to) {
					t.Errorf("x_probe sent = %v: %s", ok, got)
				}
				if from == to {
					return
				}
				want := map[string]string{
					"chatcompletions": `{"model":"m","max_tokens":64}`,
					"messages":        `{"model":"m","max_tokens":64}`,
					"responses":       `{"model":"m","max_output_tokens":64}`,
				}[to]
				if want == "" {
					want = `{}`
				}
				var members map[string]jsontext.Value
				if err := json.Unmarshal([]byte(want), &members); err != nil {
					t.Fatal(err)
				}
				for _, k := range []string{"model", "max_tokens", "max_output_tokens"} {
					if string(got[k]) != string(members[k]) {
						t.Errorf("%s = %s, want %q", k, got[k], members[k])
					}
				}
				for _, k := range []string{"messages", "contents", "input"} {
					if v, ok := got[k]; ok && !strings.Contains(string(v), "hi") {
						t.Errorf("%s was replaced: %s", k, v)
					}
				}
			})
		}
	}
}

// TestClientOptionsAreDefaults: a request's own Options are laid over the
// client's field by field, so setting one leaves the others in force, and
// Extra merges with the request's keys winning.
func TestClientOptionsAreDefaults(t *testing.T) {
	extra := func(k, v string) map[string]jsontext.Value {
		return map[string]jsontext.Value{"x_" + k: jsontext.Value(v), "x_both": jsontext.Value(v)}
	}
	client, own := extra("client", "1"), extra("own", "2")
	for name, tc := range map[string]struct {
		build func(*http.Client) fantasy.Model
		own   fantasy.Option
		want  map[string]string
	}{
		"chatcompletions": {
			func(hc *http.Client) fantasy.Model {
				c := chatcompletions.New("http://x", "")
				c.Transport.HTTP, c.Options = hc, chatcompletions.Options{MaxCompletionTokens: true, User: "client", Extra: client}
				return c
			},
			&chatcompletions.Options{User: "u", Extra: own},
			map[string]string{"max_completion_tokens": `64`, "max_tokens": ``, "user": `"u"`},
		},
		"messages": {
			func(hc *http.Client) fantasy.Model {
				c := messages.New("")
				c.Transport.HTTP, c.Options = hc, messages.Options{User: "client", Extra: client}
				return c
			},
			&messages.Options{Betas: []string{"b"}, Extra: own},
			map[string]string{"metadata": `{"user_id":"client"}`},
		},
		"responses": {
			func(hc *http.Client) fantasy.Model {
				c := responses.New("")
				c.Transport.HTTP, c.Options = hc, responses.Options{ServiceTier: "flex", User: "client", Extra: client}
				return c
			},
			&responses.Options{User: "u", Extra: own},
			map[string]string{"service_tier": `"flex"`, "user": `"u"`},
		},
		"generatecontent": {
			func(hc *http.Client) fantasy.Model {
				c := generatecontent.New("")
				c.Transport.HTTP, c.Options = hc, generatecontent.Options{CachedContent: "cachedContents/c", ThinkingLevel: "LOW", Extra: client}
				return c
			},
			// A budget replaces the client's level: the API refuses both.
			&generatecontent.Options{ThinkingBudget: new(int), Extra: own},
			map[string]string{"cachedContent": `"cachedContents/c"`, "generationConfig": `{"maxOutputTokens":64,"thinkingConfig":{"thinkingBudget":0}}`},
		},
		"converse": {
			func(hc *http.Client) fantasy.Model {
				c := &converse.Client{Options: converse.Options{AdditionalModelRequestFields: map[string]jsontext.Value{"a": jsontext.Value("1"), "b": jsontext.Value("1")}, Extra: client}}
				c.Transport.BaseURL, c.Transport.HTTP = "http://x", hc
				return c
			},
			&converse.Options{AdditionalModelRequestFields: map[string]jsontext.Value{"b": jsontext.Value("2")}, Extra: own},
			map[string]string{"additionalModelRequestFields": `{"a":1,"b":2}`},
		},
	} {
		t.Run(name, func(t *testing.T) {
			tc.want["x_client"], tc.want["x_own"], tc.want["x_both"] = "1", "2", "2"
			req := &fantasy.Request{Model: "m", MaxTokens: 64, Messages: []fantasy.Message{fantasy.User("hi")}, Options: []fantasy.Option{tc.own}}
			for range 2 { // the first request must not change the client's defaults
				got := sent(t, tc.build, req)
				for k, v := range tc.want {
					if string(got[k]) != v {
						t.Errorf("%s = %s, want %s", k, got[k], v)
					}
				}
			}
			if len(client) != 2 || len(own) != 2 {
				t.Errorf("an Extra map was written to: client %v, own %v", client, own)
			}
		})
	}
}

// TestGatewayAdapterDefaults: the defaults openrouter.Adapter and
// vercel.Adapter take behave as Client.Options does.
func TestGatewayAdapterDefaults(t *testing.T) {
	for name, tc := range map[string]struct {
		adapter chatcompletions.Adapter
		own     fantasy.Option
		want    map[string]string
	}{
		"openrouter": {
			openrouter.Adapter(&openrouter.Options{OmitUsage: true, Provider: &openrouter.Provider{Sort: "price"}}),
			&openrouter.Options{Reasoning: &openrouter.Reasoning{Effort: "low"}},
			map[string]string{"usage": ``, "provider": `{"sort":"price"}`, "reasoning": `{"effort":"low"}`},
		},
		"vercel": {
			vercel.Adapter(&vercel.Options{Gateway: &vercel.Gateway{Order: []string{"a"}}}),
			&vercel.Options{Reasoning: &vercel.Reasoning{Effort: "low"}},
			map[string]string{"providerOptions": `{"gateway":{"order":["a"]}}`, "reasoning": `{"effort":"low"}`},
		},
	} {
		t.Run(name, func(t *testing.T) {
			got := sent(t, func(hc *http.Client) fantasy.Model {
				c := &chatcompletions.Client{Adapter: tc.adapter}
				c.Transport.BaseURL, c.Transport.HTTP = "http://x", hc
				return c
			}, &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}, Options: []fantasy.Option{tc.own}})
			for k, v := range tc.want {
				if string(got[k]) != v {
					t.Errorf("%s = %s, want %s", k, got[k], v)
				}
			}
		})
	}
}

// TestEncodeErrorRetryAfter: every package's error reply says how long to
// wait in the header clients read, rounded up so none retries early, from
// the error that names the kind; without a wait the header is empty, not
// nil.
func TestEncodeErrorRetryAfter(t *testing.T) {
	for _, api := range apis {
		for _, tc := range []struct {
			err  error
			want string
		}{
			{&fantasy.Error{Kind: fantasy.ErrRateLimit, RetryAfter: 7 * time.Second}, "7"},
			{&fantasy.Error{Kind: fantasy.ErrOverloaded, RetryAfter: 1200 * time.Millisecond}, "2"},
			{&fantasy.Error{Message: "wrapper", Cause: &fantasy.Error{Kind: fantasy.ErrRateLimit, RetryAfter: time.Minute}}, "60"},
			{&fantasy.Error{Kind: fantasy.ErrRateLimit}, ""},
			{io.ErrUnexpectedEOF, ""},
			{nil, ""},
		} {
			status, header, body := codecs[api].fail(tc.err)
			if got := header.Get("Retry-After"); got != tc.want || header == nil || tc.want == "" && len(header) != 0 {
				t.Errorf("%s: %v: header %v, want Retry-After %q", api, tc.err, header, tc.want)
			}
			if status < 400 || !jsontext.Value(body).IsValid() {
				t.Errorf("%s: %v: %d %s", api, tc.err, status, body)
			}
			if tc.want == "" {
				continue
			}
			// This API's own client reads the wait back.
			hc := &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(string(body))), Request: r}, nil
			})}
			fe, ok := runModel(model(api, "http://x", hc)).err.(*fantasy.Error)
			if !ok || fe.RetryAfter <= 0 {
				t.Errorf("%s: client read %v", api, fe)
			}
		}
	}
}

// TestEncodeOptionsIDAndModel: ID and Model mean the same in every package
// whose replies name them, in a whole reply and in a stream, and neither
// lets the upstream's through.
func TestEncodeOptionsIDAndModel(t *testing.T) {
	up := fantasy.ResponseInfo{ID: "upstream-id", Model: "upstream-model"}
	resp := &fantasy.Response{Info: up, Finish: fantasy.FinishStop, Message: fantasy.Message{Parts: []fantasy.Part{fantasy.TextPart("hi")}}}
	events := []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &up},
		{Kind: fantasy.EventPartStart, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventTextDelta, Delta: "hi"},
		{Kind: fantasy.EventPartEnd, Part: &fantasy.Part{Kind: fantasy.PartText, Text: "hi"}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishStop},
	}
	for _, api := range apis {
		outputs := func(id, model string) map[string]string {
			body, err := codecs[api].response(resp, id, model)
			if err != nil {
				t.Fatal(err)
			}
			var out strings.Builder
			e := codecs[api].stream(&out, id, model)
			for _, ev := range events {
				if err := e.Event(ev); err != nil {
					t.Fatal(err)
				}
			}
			if err := e.Flush(); err != nil {
				t.Fatal(err)
			}
			return map[string]string{"response": string(body), "stream": out.String()}
		}
		named := api != "converse" // whose replies carry neither
		for name, got := range outputs("public-id", "public-model") {
			if strings.Contains(got, "upstream") || strings.Contains(got, "public-id") != named || strings.Contains(got, "public-model") != named {
				t.Errorf("%s %s with options:\n%s", api, name, got)
			}
		}
		for name, got := range outputs("", "") {
			if strings.Contains(got, "upstream-id") != named || strings.Contains(got, "upstream-model") != named {
				t.Errorf("%s %s without options:\n%s", api, name, got)
			}
		}
	}
}
