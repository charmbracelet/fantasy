package agent

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy/v2"
)

// cyclicIn describes itself with a $ref cycle: next points at $defs/a,
// which points at $defs/b, which points back at $defs/a. Following $refs
// naively looped forever here; jsonshape folds the cycle into one shared
// node.
type cyclicIn struct {
	Value string    `json:"value"`
	Next  *cyclicIn `json:"next"`
}

func (cyclicIn) JSONSchema() jsontext.Value {
	return jsontext.Value(`{"type":"object","additionalProperties":false,"required":["value"],"properties":{"value":{"type":"string"},"next":{"$ref":"#/$defs/a"}},"$defs":{"a":{"$ref":"#/$defs/b"},"b":{"$ref":"#/$defs/a"}}}`)
}

func TestNewToolCyclicRefSchemaDoesNotHang(t *testing.T) {
	done := make(chan error, 1)
	go func() {
		tool := NewTool("cyclic", "", func(context.Context, cyclicIn) (string, error) { return "ok", nil })
		run := func(input string) error {
			_, err := tool.Run(t.Context(), fantasy.ToolCall{ID: "1", Name: "cyclic", Input: jsontext.Value(input)})
			return err
		}
		for _, input := range []string{`{"value":"a","next":{"value":"b"}}`, `{"value":"a","next":null}`} {
			if err := run(input); err != nil {
				done <- fmt.Errorf("%s: %w", input, err)
				return
			}
		}
		if err := run(`{}`); err == nil || !strings.Contains(err.Error(), "missing required member(s) value") {
			done <- fmt.Errorf("missing required: %v", err)
			return
		}
		if err := run(`{"value":"a","typo":1}`); err == nil || !strings.Contains(err.Error(), "typo") {
			done <- fmt.Errorf("unknown member: %v", err)
			return
		}
		done <- nil
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("NewTool or its validator hung on a cyclic $ref schema")
	}
}
