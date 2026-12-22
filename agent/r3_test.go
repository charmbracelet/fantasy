package agent

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/transport"
)

// An http.Client.Timeout matches context.DeadlineExceeded, which Step took
// for the caller canceling.
func TestStepClientTimeoutIsNotCanceled(t *testing.T) {
	stall := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `data: {"id":"1","model":"m","choices":[{"index":0,"delta":{"content":"hi"}}]}`+"\n\n")
		w.(http.Flusher).Flush()
		<-stall
	}))
	defer srv.Close()
	defer close(stall)
	a := &Agent{
		Model:   &chatcompletions.Client{Transport: transport.Client{BaseURL: srv.URL, HTTP: &http.Client{Timeout: 50 * time.Millisecond}}},
		Request: fantasy.Request{Model: "m"},
	}
	ctx := t.Context()
	s := &State{Messages: []fantasy.Message{fantasy.User("hi")}}
	_, err := a.Step(ctx, s, nil)
	if ctx.Err() != nil {
		t.Fatal("ctx ended")
	}
	if k := fantasy.KindOf(err); k != fantasy.ErrTransient || errors.Is(err, fantasy.ErrCanceled) {
		t.Fatalf("kind %v, err %v", k, err)
	}
}

type timeoutError struct{}

func (timeoutError) Error() string        { return "Client.Timeout exceeded" }
func (timeoutError) Is(target error) bool { return target == context.DeadlineExceeded }

// A tool's own typed timeout keeps its kind while the run's ctx is live.
func TestToolTypedTimeoutKeepsKind(t *testing.T) {
	timeout := &fantasy.Error{Kind: fantasy.ErrTransient, Cause: timeoutError{}}
	a := &Agent{Tools: []Tool{{Name: "t", Schema: []byte(`{"type":"object"}`), Run: func(context.Context, fantasy.ToolCall) (Result, error) {
		return Result{}, timeout
	}}}}
	var got error
	runTools(t, a, []fantasy.ToolCall{call("1", "t", `{}`)}, func(e Event) bool {
		if d, ok := e.(ToolDone); ok {
			got = d.Err
		}
		return true
	})
	if got != error(timeout) {
		t.Fatalf("kind %v, err %v", fantasy.KindOf(got), got)
	}
}

// Appending an assistant message while calls are pending misplaced the tool
// message (one call) or lost the results (calls resolved one at a time).
func TestResolveAfterAppendedAssistant(t *testing.T) {
	for _, ids := range [][]string{{"a"}, {"a", "b"}} {
		var parts []fantasy.Part
		s := &State{}
		for _, id := range ids {
			parts = append(parts, fantasy.ToolCallPart(call(id, "t", `{}`)))
			s.Pending = append(s.Pending, call(id, "t", `{}`))
		}
		note := fantasy.Message{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{fantasy.TextPart("working on it")}}
		s.Messages = []fantasy.Message{fantasy.User("go"), {Role: fantasy.RoleAssistant, Parts: parts}, note}
		for _, id := range ids {
			if err := s.Resolve(id, Text("result "+id), nil); err != nil {
				t.Fatal(err)
			}
		}
		if len(s.Messages) != 4 || s.Messages[2].Role != fantasy.RoleTool || s.Messages[3].Role != fantasy.RoleAssistant {
			t.Fatalf("%d calls: messages %+v", len(ids), s.Messages)
		}
		got := results(s.Messages, 2)
		if len(got) != len(ids) {
			t.Fatalf("%d calls: %d results", len(ids), len(got))
		}
		for i, id := range ids {
			if got[i].CallID != id || resultText(got[i]) != "result "+id {
				t.Errorf("result %d = %+v", i, got[i])
			}
		}
	}
}

// A repaired call is recorded in the message that made it, too.
func TestApplyRepairedAfterAppendedAssistant(t *testing.T) {
	s := &State{
		Pending: []fantasy.ToolCall{call("a", "t", `{}`)},
		Messages: []fantasy.Message{
			{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{fantasy.ToolCallPart(call("a", "t", `{}`))}},
			{Role: fantasy.RoleAssistant, Parts: []fantasy.Part{fantasy.TextPart("note")}},
		},
	}
	err := s.Apply(Batch{
		Repaired: []fantasy.ToolCall{call("a", "t", `{"x":1}`)},
		Results:  []fantasy.ToolResult{{CallID: "a", Name: "t"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(s.Messages[0].Parts[0].ToolCall.Input); got != `{"x":1}` || s.Messages[1].Role != fantasy.RoleTool {
		t.Fatalf("messages %+v", s.Messages)
	}
}

// Replacing *s at StepDone left the guard Run took held forever, so every
// earlier copy stayed busy.
func TestReplacedStateReleasesItsGuard(t *testing.T) {
	a := &Agent{Model: script()}
	s := &State{Messages: []fantasy.Message{fantasy.User("hi")}}
	var snapshot State
	for ev, err := range a.Run(t.Context(), s) {
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := ev.(StepDone); ok {
			snapshot = *s
			*s = State{}
		}
	}
	if _, err := a.Step(t.Context(), &snapshot, nil); err != nil {
		t.Fatal(err)
	}
}
