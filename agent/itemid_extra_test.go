package agent_test

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/agent"
	"charm.land/fantasy/v2/api/responses"
	"charm.land/fantasy/v2/transport"
)

type responseFake struct {
	bodies []string
	sent   [][]byte
}

func (f *responseFake) RoundTrip(req *http.Request) (*http.Response, error) {
	b, _ := io.ReadAll(req.Body)
	f.sent = append(f.sent, bytes.Clone(b))
	body := f.bodies[len(f.sent)-1]
	return &http.Response{
		StatusCode: 200,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}, nil
}

func respSSE(events ...string) string {
	var b strings.Builder
	for _, e := range events {
		b.WriteString("data: " + e + "\n\n")
	}
	return b.String()
}

// TestAgentResponsesItemID: a run over a Responses stream exposes the
// function_call item id on the agent's tool-call events, preserves it in
// State (including through JSON persistence), and does not send it in the
// next request.
func TestAgentResponsesItemID(t *testing.T) {
	first := respSSE(
		`{"type":"response.created","response":{"id":"resp_1","model":"m","status":"in_progress","output":[]}}`,
		`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_item","type":"function_call","call_id":"call_1","name":"echo","arguments":""}}`,
		`{"type":"response.function_call_arguments.delta","output_index":0,"delta":"{}"}`,
		`{"type":"response.output_item.done","output_index":0,"item":{"id":"fc_item","type":"function_call","call_id":"call_1","name":"echo","arguments":"{}","status":"completed"}}`,
		`{"type":"response.completed","response":{"id":"resp_1","model":"m","status":"completed","usage":{"input_tokens":1,"output_tokens":1}}}`,
	)
	second := respSSE(
		`{"type":"response.created","response":{"id":"resp_2","model":"m","status":"in_progress","output":[]}}`,
		`{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_1","type":"message"}}`,
		`{"type":"response.output_text.delta","output_index":0,"delta":"done"}`,
		`{"type":"response.output_item.done","output_index":0,"item":{"id":"msg_1","type":"message","content":[{"type":"output_text","text":"done"}]}}`,
		`{"type":"response.completed","response":{"id":"resp_2","model":"m","status":"completed","usage":{"input_tokens":1,"output_tokens":1}}}`,
	)
	f := &responseFake{bodies: []string{first, second}}
	model := &responses.Client{Transport: transport.Client{BaseURL: "http://fake/v1", HTTP: &http.Client{Transport: f}}}
	a := &agent.Agent{
		Model: model,
		Tools: []agent.Tool{{
			Name:   "echo",
			Schema: []byte(`{"type":"object"}`),
			Run: func(context.Context, fantasy.ToolCall) (agent.Result, error) {
				return agent.Text("ok"), nil
			},
		}},
	}
	s := &agent.State{Messages: []fantasy.Message{fantasy.User("hi")}}
	var (
		starts, deltas int
		seenCall       []string
	)
	for ev, err := range a.Run(t.Context(), s) {
		if err != nil {
			t.Fatal(err)
		}
		switch ev := ev.(type) {
		case agent.ToolInputStart:
			starts++
			if ev.ItemID != "fc_item" || ev.CallID != "call_1" {
				t.Errorf("ToolInputStart %+v", ev)
			}
		case agent.ToolInputDelta:
			deltas++
			if ev.ItemID != "fc_item" || ev.CallID != "call_1" {
				t.Errorf("ToolInputDelta %+v", ev)
			}
		case agent.ResponseDone:
			for _, c := range ev.Calls {
				if c.ItemID != "fc_item" {
					t.Errorf("ResponseDone call %+v", c)
				}
				seenCall = append(seenCall, c.ItemID)
			}
		case agent.ToolStart:
			if ev.Call.ItemID != "fc_item" {
				t.Errorf("ToolStart %+v", ev.Call)
			}
		case agent.ToolDone:
			if ev.Call.ItemID != "fc_item" {
				t.Errorf("ToolDone %+v", ev.Call)
			}
		}
	}
	if starts != 1 || deltas != 1 || len(seenCall) != 1 {
		t.Fatalf("events: starts=%d deltas=%d calls=%d", starts, deltas, len(seenCall))
	}
	calls := s.Messages[1].ToolCalls()
	if len(calls) != 1 || calls[0].ItemID != "fc_item" || calls[0].ID != "call_1" {
		t.Fatalf("history call %+v", calls)
	}
	// State persists through JSON with ItemID.
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var back agent.State
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if got := back.Messages[1].ToolCalls()[0].ItemID; got != "fc_item" {
		t.Fatalf("persisted ItemID %q", got)
	}

	if len(f.sent) != 2 {
		t.Fatalf("sent %d requests", len(f.sent))
	}
	next := f.sent[1]
	if bytes.Contains(next, []byte("fc_item")) || bytes.Contains(next, []byte("item_id")) {
		t.Fatalf("ItemID sent in next request: %s", next)
	}
	if !bytes.Contains(next, []byte(`"call_id":"call_1"`)) {
		t.Fatalf("tool result not matched by call id: %s", next)
	}
	if !bytes.Contains(next, []byte(`"type":"function_call_output"`)) {
		t.Fatalf("missing function_call_output: %s", next)
	}
}
