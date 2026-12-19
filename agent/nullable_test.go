package agent

import (
	"context"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/schema"
)

// A null is valid wherever the schema does not constrain the type, and
// a pointer field is optional and may be null.
func TestToolNullAndPointerFields(t *testing.T) {
	type in struct {
		Any   any            `json:"any"`
		Extra map[string]any `json:"extra"`
		N     *int           `json:"n"`
		S     *string        `json:"s"`
		Sub   *struct {
			X int `json:"x"`
		} `json:"sub"`
		Name string `json:"name"`
	}
	var got in
	var tool = NewTool("t", "d", func(_ context.Context, i in) (string, error) { got = i; return "ok", nil })
	for _, tc := range []struct {
		input   string
		wantErr string
	}{
		{`{"any":null,"extra":{"k":null},"name":"x"}`, ""},
		{`{"any":null,"extra":{},"n":null,"s":null,"sub":null,"name":"x"}`, ""},
		{`{"any":1,"extra":{},"n":5,"s":"y","sub":{"x":1},"name":"x"}`, ""},
		{`{"any":1,"extra":{},"name":"x","n":"five"}`, "n"},
		{`{"any":1,"extra":{},"name":"x","sub":{"x":null}}`, "must not be null"},
		{`{"any":1,"extra":{},"name":null}`, "must not be null"},
		{`{"any":1,"extra":{}}`, "missing required member(s) name"},
		{`{"extra":{},"name":"x"}`, "missing required member(s) any"}, // unconstrained is not nullable-named: it must be sent
		{`{"any":1,"name":"x"}`, "missing required member(s) extra"},
	} {
		got = in{}
		res, err := tool.Run(t.Context(), fantasy.ToolCall{Name: "t", Input: []byte(tc.input)})
		switch {
		case tc.wantErr == "" && err != nil:
			t.Errorf("%s: %v", tc.input, err)
		case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
			t.Errorf("%s: err %v (%v), want %q", tc.input, err, res, tc.wantErr)
		}
	}
	if _, err := tool.Run(t.Context(), fantasy.ToolCall{Name: "t", Input: []byte(`{"any":1,"extra":{},"n":5,"s":"y","sub":{"x":1},"name":"x"}`)}); err != nil ||
		got.Name != "x" || got.N == nil || *got.N != 5 || got.Sub == nil || got.Sub.X != 1 {
		t.Errorf("decoded input = %+v (%v)", got, err)
	}
}

func TestSchemaForPointerFields(t *testing.T) {
	type in struct {
		N *int `json:"n"`
		M int  `json:"m"`
	}
	const want = `{"type":"object","properties":{"n":{"anyOf":[{"type":"integer"},{"type":"null"}]},"m":{"type":"integer"}},"required":["n","m"],"additionalProperties":false}`
	if got := string(schema.For[in]()); got != want {
		t.Errorf("schema = %s\nwant     %s", got, want)
	}
}
