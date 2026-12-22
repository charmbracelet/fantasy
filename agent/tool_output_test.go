package agent_test

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/agent"
)

func runOutput[Out any](t *testing.T, out Out, fail error) (agent.Result, error) {
	t.Helper()
	tool := agent.NewTool("out", "", func(context.Context, struct{}) (Out, error) { return out, fail })
	return tool.Run(t.Context(), fantasy.ToolCall{ID: "c", Name: "out", Input: jsontext.Value(`{}`)})
}

func resultText(r agent.Result) string { return fantasy.Message{Parts: r.Parts}.Text() }

func TestNewToolResultPointer(t *testing.T) {
	res := &agent.Result{Parts: []fantasy.Part{fantasy.TextPart("done")}, Meta: "secret", Halt: true}
	r, err := runOutput(t, res, nil)
	if err != nil || !r.Halt || r.Meta != "secret" || len(r.Parts) != 1 || resultText(r) != "done" {
		t.Errorf("*Result: %+v, %v", r, err)
	}

	boom := errors.New("boom")
	r, err = runOutput(t, res, boom)
	if err != boom || !r.Halt || resultText(r) != "done" {
		t.Errorf("*Result with an error: %+v, %v", r, err)
	}

	for _, fail := range []error{nil, boom} {
		r, err = runOutput[*agent.Result](t, nil, fail)
		if err != fail || r.Halt || r.Meta != nil || len(r.Parts) != 0 {
			t.Errorf("nil *Result: %+v, %v", r, err)
		}
	}

	// Through an any, the dynamic type decides.
	r, err = runOutput[any](t, res, nil)
	if err != nil || !r.Halt || resultText(r) != "done" {
		t.Errorf("any holding *Result: %+v, %v", r, err)
	}
}

func TestNewToolOutputSerialization(t *testing.T) {
	type name string
	for _, tc := range []struct {
		name string
		run  func() (agent.Result, error)
		want string
	}{
		{"string", func() (agent.Result, error) { return runOutput(t, "a", nil) }, `a`},
		{"named string", func() (agent.Result, error) { return runOutput(t, name("a"), nil) }, `"a"`},
		{"bytes", func() (agent.Result, error) { return runOutput(t, []byte("x"), nil) }, `"eA=="`},
		{"nil bytes", func() (agent.Result, error) { return runOutput[[]byte](t, nil, nil) }, `""`},
		{"nil slice", func() (agent.Result, error) { return runOutput[[]int](t, nil, nil) }, `[]`},
		{"nil map", func() (agent.Result, error) { return runOutput[map[string]int](t, nil, nil) }, `{}`},
		{"nil pointer", func() (agent.Result, error) { return runOutput[*int](t, nil, nil) }, `null`},
	} {
		r, err := tc.run()
		if err != nil || resultText(r) != tc.want {
			t.Errorf("%s: %q, %v; want %q", tc.name, resultText(r), err, tc.want)
		}
	}
}
