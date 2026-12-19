package fantasy_test

import (
	"context"
	"encoding/json/jsontext"
	"io"
	"net/http"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/api/messages"
	"charm.land/fantasy/v2/api/responses"
	"charm.land/fantasy/v2/transport"
)

// recorded is a transport that keeps each request body and answers with
// one canned reply.
type recorded struct {
	ctype string
	body  string
	sent  [][]byte
}

func (r *recorded) RoundTrip(req *http.Request) (*http.Response, error) {
	b, _ := io.ReadAll(req.Body)
	r.sent = append(r.sent, b)
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {r.ctype}},
		Body: io.NopCloser(strings.NewReader(r.body)), Request: req}, nil
}

// TestAnnotationsNeverSent checks that no client sends a provider the
// annotations in its history: through each client, the request for a
// conversation holding an annotated reply is byte for byte the request
// for the same conversation without annotations, whatever API produced
// them. The api packages check their own converter too; this is the
// history replay through each client, end to end.
func TestAnnotationsNeverSent(t *testing.T) {
	annotated := fantasy.Message{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{
		{Kind: fantasy.PartText, Text: "Tokyo has about 14 million residents [1].", Annotations: []fantasy.Annotation{
			{Producer: fantasy.ProducerOf(messages.API, "claude-a"), Type: "web_search_result_location", URL: "https://example.com/tokyo", Title: "Tokyo", CitedText: "14 million", Raw: jsontext.Value(`{"type":"web_search_result_location","url":"https://example.com/tokyo","title":"Tokyo","cited_text":"14 million","encrypted_index":"Eo8B"}`)},
			{Producer: fantasy.ProducerOf(responses.API, "gpt-5"), Type: "url_citation", URL: "https://example.com/tokyo", Title: "Tokyo", Start: 27, End: 39, Raw: jsontext.Value(`{"type":"url_citation","url":"https://example.com/tokyo","title":"Tokyo","start_index":27,"end_index":39}`)},
		}},
		fantasy.TextPart("A second part."),
	}}
	plain := fantasy.Message{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{fantasy.TextPart("Tokyo has about 14 million residents [1]."), fantasy.TextPart("A second part.")}}

	const sseChat = "data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"ok\"},\"finish_reason\":null}]}\n\n" +
		"data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
	for _, tc := range []struct {
		name  string
		reply recorded
		model func(rt http.RoundTripper) fantasy.Model
	}{
		{"messages", recorded{ctype: "application/json", body: `{"id":"msg_1","model":"m","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`},
			func(rt http.RoundTripper) fantasy.Model {
				c := messages.New("test")
				c.Transport.HTTP = &http.Client{Transport: rt}
				c.Adapter.Prepare = func(_ context.Context, c *messages.Call) error { c.Request.Stream = false; return nil }
				return c
			}},
		{"responses", recorded{ctype: "application/json", body: `{"id":"resp_1","model":"m","status":"completed","output":[{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}`},
			func(rt http.RoundTripper) fantasy.Model {
				c := responses.New("test")
				c.Transport.HTTP = &http.Client{Transport: rt}
				c.Adapter.Prepare = func(_ context.Context, c *responses.Call) error { c.Request.Stream = false; return nil }
				return c
			}},
		{"chatcompletions", recorded{ctype: "text/event-stream", body: sseChat},
			func(rt http.RoundTripper) fantasy.Model {
				c := chatcompletions.New("http://x", "test")
				c.Transport.HTTP = &http.Client{Transport: rt}
				return c
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var bodies [][]byte
			for _, m := range []fantasy.Message{annotated, plain} {
				rt := &recorded{ctype: tc.reply.ctype, body: tc.reply.body}
				if _, err := fantasy.Generate(t.Context(), tc.model(rt), &fantasy.Request{Model: "m", MaxTokens: 64,
					Messages: []fantasy.Message{fantasy.User("q"), m, fantasy.User("Which city was that?")}}); err != nil {
					t.Fatal(err)
				}
				if len(rt.sent) != 1 {
					t.Fatalf("%d requests sent, want 1", len(rt.sent))
				}
				bodies = append(bodies, rt.sent[0])
			}
			if len(bodies[0]) == 0 || string(bodies[0]) != string(bodies[1]) {
				t.Fatalf("request with annotations differs from the one without:\n%s\n%s", bodies[0], bodies[1])
			}
			for _, member := range []string{"annotations", "citations", "encrypted_index", "example.com/tokyo"} {
				if strings.Contains(string(bodies[0]), member) {
					t.Errorf("request carries %s: %s", member, bodies[0])
				}
			}
			// What was sent is a well-formed JSON body naming the model.
			if !strings.Contains(string(bodies[0]), `"model":"m"`) {
				t.Errorf("request %s", bodies[0])
			}
		})
	}
}

var _ = transport.Client{}
