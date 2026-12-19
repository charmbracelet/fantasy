package responses

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
)

// The API answers 400 to max_output_tokens below 16; fail before sending.
func TestMinOutputTokens(t *testing.T) {
	for _, n := range []int{1, 8, 15} {
		_, err := NewRequest(&fantasy.Request{Model: "m", MaxTokens: n, Messages: []fantasy.Message{fantasy.User("hi")}}, nil)
		var fe *fantasy.Error
		if !errors.As(err, &fe) || fe.Kind != fantasy.ErrInvalidRequest || fe.Param != "max_output_tokens" || !strings.Contains(fe.Message, "16") {
			t.Errorf("MaxTokens %d: %#v", n, err)
		}
	}
	for _, n := range []int{0, 16, 17, 4096} {
		w, err := NewRequest(&fantasy.Request{Model: "m", MaxTokens: n, Messages: []fantasy.Message{fantasy.User("hi")}}, nil)
		if err != nil || w.MaxOutputTokens != n {
			t.Errorf("MaxTokens %d: %v %+v", n, err, w)
		}
	}
}

// An event type the client does not handle may carry members of any shape:
// response.mcp_call_arguments.delta has an object delta, and the stream must
// ignore it rather than fail.
func TestUnknownEventMembersIgnored(t *testing.T) {
	for _, ev := range []string{
		`{"type":"response.mcp_call_arguments.delta","output_index":0,"item_id":"mcp_1","delta":{"x":1}}`,
		`{"type":"response.future.thing","delta":[1],"message":{"a":1},"code":{},"param":[],"output_index":"x","item":7,"response":"r","error":[]}`,
		`{"type":"response.content_part.added","delta":{"x":1},"output_index":{}}`,
	} {
		r, evs, err := run(t, sseBody(evCreated, ev, evCompleted))
		if err != nil {
			t.Errorf("%s: %v", ev, err)
			continue
		}
		if r.Finish != fantasy.FinishStop || len(evs) == 0 {
			t.Errorf("%s: finish %v, %d events", ev, r.Finish, len(evs))
		}
	}
}

// Handled types stay strict: a wrong-typed member is still an error.
func TestKnownEventMembersChecked(t *testing.T) {
	_, _, err := run(t, sseBody(evCreated, `{"type":"response.output_text.delta","output_index":0,"delta":{"x":1}}`, evCompleted))
	if err == nil {
		t.Fatal("object delta on response.output_text.delta accepted")
	}
}

// Member order is not guaranteed: an unhandled type is skipped whether its
// odd-shaped members come before or after type, through each decoder and
// through the client. A handled type with a wrong-typed member still errors.
func TestUnknownEventAnyMemberOrder(t *testing.T) {
	unknown := []string{
		`{"type":"response.mcp_call_arguments.delta","output_index":0,"item_id":"mcp_1","delta":{"x":1},"item":7,"response":"r"}`,
		`{"delta":{"x":1},"type":"response.mcp_call_arguments.delta"}`,
		`{"type":"response.new_thing","delta":{"x":1},"message":{"y":2}}`,
		`{"message":{"y":2},"delta":[1],"output_index":"x","item":7,"response":"r","error":[],"code":{},"type":"response.new_thing","param":[]}`,
		`{"delta":{"x":1},"type":"response.new_thing","type":"response.output_text.delta"}`,
	}
	wrong := []string{
		`{"type":"response.output_text.delta","delta":{"x":1}}`,
		`{"delta":{"x":1},"type":"response.output_text.delta"}`,
		`{"output_index":"x","type":"response.output_item.added"}`,
		`{"delta":{"x":1}}`, // no type at all: members are decoded, so this errors
	}
	var x eventDecoder
	for _, ev := range unknown {
		var e StreamEvent
		if err := x.slow([]byte(ev), &e); err != nil || e.Type == "" || e.Delta != "" || e.Error.Message != "" {
			t.Errorf("jsontext path %s: %v %+v", ev, err, e)
		}
		var ok StreamEvent
		if err := x.decode([]byte(ev), &ok); err != nil || ok.Type != e.Type || ok.Delta != "" {
			t.Errorf("eventDecoder %s: %v %+v, want %+v", ev, err, ok, e)
		}
		var viaJSON StreamEvent
		if err := json.Unmarshal([]byte(ev), &viaJSON, jsontext.AllowDuplicateNames(true)); err != nil || viaJSON.Type != e.Type {
			t.Errorf("UnmarshalJSONFrom %s: %v %+v", ev, err, viaJSON)
		}
		if _, _, err := run(t, sseBody(evCreated, ev, evCompleted)); err != nil {
			t.Errorf("client %s: %v", ev, err)
		}
	}
	// The scanner declines what fails before type, so jsontext decides; it
	// must also accept the well-formed ones itself, type first or last.
	for _, ev := range []string{unknown[0], `{"output_index":1,"type":"response.new_thing"}`} {
		var e StreamEvent
		if !x.fast.event([]byte(ev), &e) {
			t.Errorf("fast path declined %s", ev)
		}
	}
	for _, ev := range []string{unknown[1], unknown[3]} {
		var e StreamEvent
		if x.fast.event([]byte(ev), &e) {
			t.Errorf("fast path accepted a member that fails before type: %s", ev)
		}
	}
	for _, ev := range wrong {
		var e StreamEvent
		if x.fast.event([]byte(ev), &e) {
			t.Errorf("fast path accepted %s", ev)
		}
		if err := x.slow([]byte(ev), &e); err == nil {
			t.Errorf("jsontext path accepted %s", ev)
		}
		if _, _, err := run(t, sseBody(evCreated, ev, evCompleted)); err == nil {
			t.Errorf("client accepted %s", ev)
		}
	}
}
