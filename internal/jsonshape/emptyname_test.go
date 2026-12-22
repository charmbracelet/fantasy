package jsonshape_test

import (
	"context"
	"encoding/json/jsontext"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/agent"
	"charm.land/fantasy/v2/fantasytest"
	"charm.land/fantasy/v2/object"
)

// emptyNameInput is a member named "" holding the wrong kind, which made
// naming its path panic.
const emptyNameInput = `{"m":{"a":{"":{}}}}`

type emptyNameArgs struct {
	M map[string]map[string]string `json:"m"`
}

func TestEmptyMemberNameGenerate(t *testing.T) {
	turn := fantasytest.Turn{Parts: []fantasy.Part{{Kind: fantasy.PartToolCall, ToolCall: &fantasy.ToolCall{Name: "args", Input: jsontext.Value(emptyNameInput)}}}}
	m := &fantasytest.Fake{Reply: func(context.Context, int, *fantasy.Request) fantasytest.Turn { return turn }}
	_, err := object.Generate[emptyNameArgs](t.Context(), m, object.Call{
		Name: "args", Mode: object.ModeTool,
		Request: fantasy.Request{Messages: []fantasy.Message{fantasy.User("go")}},
	})
	if err == nil || !strings.Contains(err.Error(), `m.a."": expected string, got object`) {
		t.Fatalf("err %v", err)
	}
}

func TestEmptyMemberNameTool(t *testing.T) {
	tool := agent.NewTool("args", "d", func(context.Context, emptyNameArgs) (agent.Result, error) {
		t.Error("ran with invalid input")
		return agent.Result{}, nil
	})
	_, err := tool.Run(t.Context(), fantasy.ToolCall{ID: "1", Name: "args", Input: jsontext.Value(emptyNameInput)})
	if err == nil || !strings.Contains(err.Error(), `m.a."": expected string, got object`) {
		t.Fatalf("err %v", err)
	}
}
