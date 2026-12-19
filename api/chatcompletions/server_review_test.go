package chatcompletions

import (
	"errors"
	"testing"

	"charm.land/fantasy/v2"
)

// TestDecodeRequestRejectsTopLevelDuplicates: a repeated top-level member
// name is rejected, not merged: two messages arrays must not become two
// turns, nor two temperatures the last of which silently wins.
func TestDecodeRequestRejectsTopLevelDuplicates(t *testing.T) {
	for _, tc := range []struct{ body, param string }{
		{`{"model":"m","messages":[{"role":"user","content":"a"}],"messages":[{"role":"user","content":"b"}]}`, "messages"},
		{`{"model":"m","messages":[{"role":"user","content":"hi"}],"temperature":0.5,"temperature":2}`, "temperature"},
		{`{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"f"}}],"tools":[{"type":"function","function":{"name":"g"}}]}`, "tools"},
		{`{"model":"m","messages":[{"role":"user","content":"hi"}],"stream":true,"stream":false}`, "stream"},
		{`{"model":"m","messages":[{"role":"user","content":"hi"}],"tool_choice":"auto","tool_choice":null}`, "tool_choice"},
		{`{"model":"a","model":"b","messages":[{"role":"user","content":"hi"}]}`, "model"},
		{`{"model":"m","messages":[{"role":"user","content":"hi"}],"x":1,"x":2}`, "x"},
		{`{"model":"m","messages":[{"role":"user","content":"hi"}],"x":"\u0078","x":"y"}`, "x"},
	} {
		req, err := DecodeRequest([]byte(tc.body))
		if err == nil {
			t.Errorf("%s: accepted %+v", tc.body, req)
			continue
		}
		var fe *fantasy.Error
		if !errors.As(err, &fe) || fe.Kind != fantasy.ErrInvalidRequest || fe.Param != tc.param {
			t.Errorf("%s: got %v, want ErrInvalidRequest naming %q", tc.body, err, tc.param)
		}
	}
	// One occurrence of an escaped name is not a duplicate.
	if _, err := DecodeRequest([]byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],"x":"\u0078"}`)); err != nil {
		t.Errorf("single escaped name rejected: %v", err)
	}
}
