package api_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/api/converse"
	"charm.land/fantasy/v2/api/generatecontent"
	"charm.land/fantasy/v2/api/messages"
	"charm.land/fantasy/v2/api/responses"
	"charm.land/fantasy/v2/sse"
)

// The five wire APIs are exercised through their public clients, over
// real or faked HTTP, so what is checked is what a caller sees.

var apis = []string{"chatcompletions", "messages", "responses", "generatecontent", "converse"}

type result struct {
	events []fantasy.Event
	err    error
}

func (r result) finished() bool {
	return r.err == nil && len(r.events) > 0 && r.events[len(r.events)-1].Kind == fantasy.EventFinish
}

// model builds api's client against base. converse has no SSE of its own:
// like the Bedrock adapter it takes an event source, here plain SSE.
func model(api, base string, hc *http.Client) fantasy.Model {
	switch api {
	case "chatcompletions":
		c := chatcompletions.New(base, "")
		c.Transport.HTTP = hc
		return c
	case "messages":
		c := messages.New("")
		c.Transport.BaseURL = base
		c.Transport.HTTP = hc
		return c
	case "responses":
		c := responses.New("")
		c.Transport.BaseURL = base
		c.Transport.HTTP = hc
		return c
	case "generatecontent":
		c := generatecontent.New("")
		c.Transport.BaseURL = base
		c.Transport.HTTP = hc
		return c
	case "converse":
		c := &converse.Client{}
		c.Transport.BaseURL = base
		c.Transport.HTTP = hc
		return c
	}
	panic(api)
}

// sseModel is model, but converse reads SSE as the Bedrock adapter reads
// its own framing.
func sseModel(api, base string, hc *http.Client) fantasy.Model {
	m := model(api, base, hc)
	if c, ok := m.(*converse.Client); ok {
		c.Adapter.Events = func(resp *http.Response) sse.Source { return sse.NewReader(resp.Body) }
	}
	return m
}

func runModel(m fantasy.Model) result {
	req := &fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("hi")}}
	var r result
	for ev, err := range m.Stream(context.Background(), req) {
		if err != nil {
			r.err = err
			break
		}
		r.events = append(r.events, ev)
	}
	return r
}

func serve(t *testing.T, ctype, body string) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		if ctype != "" {
			w.Header().Set("Content-Type", ctype)
		} else {
			w.Header()["Content-Type"] = nil // net/http would sniff one
		}
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// run answers every request with a 200 of the given type and body.
func run(t *testing.T, api, ctype, body string) result {
	t.Helper()
	srv := serve(t, ctype, body)
	return runModel(model(api, srv.URL, nil))
}

// runSSE is run for streams: converse gets its SSE event source.
func runSSE(t *testing.T, api, ctype, body string) result {
	t.Helper()
	srv := serve(t, ctype, body)
	return runModel(sseModel(api, srv.URL, nil))
}

// rtBody is a RoundTripper answering 200 with a fixed body reader.
type rtBody struct {
	ctype string
	body  func() io.ReadCloser
}

func (r rtBody) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		io.Copy(io.Discard, req.Body)
		req.Body.Close()
	}
	h := http.Header{}
	h.Set("Content-Type", r.ctype)
	return &http.Response{StatusCode: 200, Header: h, Body: r.body(), Request: req, ProtoMajor: 1, ProtoMinor: 1}, nil
}

// errAfter yields s, then err instead of EOF.
type errAfter struct {
	s   string
	err error
}

func (e *errAfter) Read(p []byte) (int, error) {
	if e.s == "" {
		return 0, e.err
	}
	n := copy(p, e.s)
	e.s = e.s[n:]
	return n, nil
}

// streamBody is a complete valid SSE body for api.
func streamBody(api string) string {
	switch api {
	case "chatcompletions":
		return "data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\n" +
			"data: {\"id\":\"c\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
			"data: [DONE]\n\n"
	case "messages":
		return "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"x\",\"usage\":{\"input_tokens\":1}}}\n\n" +
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\n" +
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	case "responses":
		return "data: {\"type\":\"response.created\",\"response\":{\"id\":\"r\",\"model\":\"m\"}}\n\n" +
			"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\",\"status\":\"completed\"}}\n\n"
	case "generatecontent":
		return "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"hi\"}]}}]}\n\n" +
			"data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"!\"}]},\"finishReason\":\"STOP\"}]}\n\n"
	case "converse":
		return "event: messageStart\ndata: {\"role\":\"assistant\"}\n\n" +
			"event: contentBlockDelta\ndata: {\"contentBlockIndex\":0,\"delta\":{\"text\":\"hi\"}}\n\n" +
			"event: messageStop\ndata: {\"stopReason\":\"end_turn\"}\n\n"
	}
	panic(api)
}

// replyBody is the same answer as one JSON reply.
var replyBody = map[string]string{
	"chatcompletions": `{"id":"c","model":"m","choices":[{"index":0,"message":{"content":"hi"},"finish_reason":"stop"}]}`,
	"messages":        `{"id":"m","type":"message","role":"assistant","model":"x","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`,
	"responses":       `{"id":"r","model":"m","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hi"}]}]}`,
	"generatecontent": `{"candidates":[{"content":{"parts":[{"text":"hi"}]},"finishReason":"STOP"}]}`,
	"converse":        `{"output":{"message":{"role":"assistant","content":[{"text":"hi"}]}},"stopReason":"end_turn"}`,
}

// errorBodies are each API's own error shape, with the kind it means.
var errorBodies = map[string]struct {
	body string
	kind fantasy.ErrorKind
}{
	"chatcompletions": {`{"error":{"message":"You exceeded your current quota","type":"insufficient_quota","code":"insufficient_quota"}}`, fantasy.ErrQuota},
	"messages":        {`{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`, fantasy.ErrAuth},
	"responses":       {`{"error":{"message":"You exceeded your current quota","type":"insufficient_quota","code":"insufficient_quota"}}`, fantasy.ErrQuota},
	"generatecontent": {`{"error":{"code":403,"message":"API key not valid","status":"PERMISSION_DENIED"}}`, fantasy.ErrAuth},
	// The core client does not know AWS exception names (the Bedrock
	// adapter does, through Adapter.Error), so only the message survives.
	"converse": {`{"__type":"AccessDeniedException","message":"not authorized"}`, fantasy.ErrUnknown},
}
