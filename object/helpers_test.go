package object

import (
	"encoding/json/jsontext"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/fantasytest"
)

type person struct {
	Name string `json:"name" description:"the person's name"`
	Age  int    `json:"age"`
	City string `json:"city"`
}

const aliceJSON = `{"name":"Alice","age":30,"city":"Paris"}`

var alice = person{"Alice", 30, "Paris"}

var usage1 = fantasy.Usage{InputTokens: 100, OutputTokens: 10}

func textTurn(s string) fantasytest.Turn {
	return fantasytest.Turn{Parts: []fantasy.Part{fantasy.TextPart(s)}, Usage: usage1}
}

func toolTurn(name, input string) fantasytest.Turn {
	return fantasytest.Turn{Parts: []fantasy.Part{fantasy.ToolCallPart(fantasy.ToolCall{Name: name, Input: jsontext.Value(input)})}, Usage: usage1}
}

// rawToolTurn is a tool call whose arguments did not parse.
func rawToolTurn(name, raw string) fantasytest.Turn {
	return fantasytest.Turn{Parts: []fantasy.Part{fantasy.ToolCallPart(fantasy.ToolCall{Name: name, Input: jsontext.Value(raw), Invalid: true})}, Usage: usage1}
}

func template() fantasy.Request {
	return fantasy.Request{Model: "m", Messages: []fantasy.Message{fantasy.User("Alice, 30, Paris")}, MaxTokens: 500}
}

func newFake(turns ...fantasytest.Turn) *fantasytest.Fake { return &fantasytest.Fake{Turns: turns} }

// sum returns n times usage1.
func sum(n int64) fantasy.Usage {
	return fantasy.Usage{InputTokens: n * usage1.InputTokens, OutputTokens: n * usage1.OutputTokens}
}

func must[T any](t testing.TB, v T, err error) T {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func asError(t testing.TB, err error) *Error {
	t.Helper()
	e, ok := err.(*Error)
	if !ok {
		t.Fatalf("error is %T (%v), want *object.Error", err, err)
	}
	return e
}
