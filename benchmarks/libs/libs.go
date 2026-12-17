// Package libs wraps each library behind the same two calls so every
// workload feeds them identical inputs.
package libs

import (
	"context"
	"net/http"

	"charm.land/fantasy/v2/benchmarks/fixture"
)

// Client is one library configured against a base URL.
type Client interface {
	// Build converts the app conversation into the library's request type.
	Build(c *fixture.Conv) any
	// Send streams req and assembles the result the way a user of the
	// library would. first runs once, at the first content delta.
	Send(ctx context.Context, req any, first func()) (fixture.Result, error)
}

// Lib is one library under test. New takes the server root, e.g.
// http://127.0.0.1:1234; OpenAI-style libs post to /v1/chat/completions,
// Anthropic-style libs to /v1/messages.
type Lib struct {
	Name, API string
	New       func(baseURL string, hc *http.Client) Client
}

// All lists the libraries in report order.
var All = []Lib{
	{"fantasy v2 chatcompletions", fixture.OpenAI, newV2CC},
	{"fantasy v1 openaicompat", fixture.OpenAI, newV1OAI},
	{"openai-go v3", fixture.OpenAI, newOpenAI},
	{"fantasy v2 messages", fixture.Anthropic, newV2Msg},
	{"fantasy v1 anthropic", fixture.Anthropic, newV1Ant},
	{"anthropic-sdk-go", fixture.Anthropic, newAnthropic},
}

// Find returns the library called name.
func Find(name string) (Lib, bool) {
	for _, l := range All {
		if l.Name == name {
			return l, true
		}
	}
	return Lib{}, false
}

// once calls f the first time it runs.
type once struct {
	f    func()
	done bool
}

func (o *once) do() {
	if !o.done {
		o.done = true
		if o.f != nil {
			o.f()
		}
	}
}
