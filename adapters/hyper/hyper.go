// Package hyper runs models through Charm Hyper, Charm's model gateway
// and the default provider of Crush.
//
// Hyper speaks OpenAI chat completions at /v1/chat/completions, which is
// what Crush uses and what New returns. It also answers /v1/messages and
// /v1/responses (checked live, December 2026); Crush does not use them, so
// this package does not wrap them. Both need Hyper's Bearer auth, not the
// x-api-key header messages.New sets; messages.DefaultPath already starts
// with /v1, responses.DefaultPath does not:
//
//	m := &messages.Client{Transport: transport.Client{BaseURL: hyper.DefaultBaseURL, Auth: transport.Bearer(key)}}
//	r := &responses.Client{Transport: transport.Client{BaseURL: hyper.DefaultBaseURL + "/v1", Auth: transport.Bearer(key)}}
//
// Hyper's wire differs from OpenAI's (checked live on staging):
//   - It ignores stop and response_format (json_schema): replies run past
//     stop sequences and come back as prose.
//   - Reasoning models ignore max_tokens; only non-reasoning models stop
//     with finish_reason "length".
//   - Models advertise efforts low, high and max. The adapter maps every
//     fantasy effort onto them and pairs it with Hyper's "thinking"
//     switch, which some models (qwen3.8-flash) need to turn reasoning off.
//   - usage carries cost {"usd", "hypercredits"}; usd becomes
//     Usage.CostUSD. The balance is at GET /v1/credits.
//   - Prism models (prism, prism-core, prism-flash) route each request to
//     another model and name it in response headers; see Prism.
//
// Errors are OpenAI-shaped: 401 authentication_error (ErrAuth), 404
// "model not found" (ErrNotFound), 500 server_error (ErrTransient). The
// out-of-credits reply is unverified (never triggered live): status 402,
// or a message like "insufficient credits", maps to ErrQuota.
package hyper

import (
	"context"
	"encoding/json/jsontext"

	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/transport"
)

const (
	// DefaultBaseURL is the production gateway, with no /v1: the adapter
	// adds the version to the path (see the package comment for building
	// messages and responses clients on it). Point
	// Client.Transport.BaseURL elsewhere for another deployment; Crush
	// reads it from HYPER_URL.
	DefaultBaseURL = "https://hyper.charm.land"
	// Name is the provider's name.
	Name = "hyper"
)

// path is where chat completions are POSTed, relative to the base URL.
const path = "/v1/chat/completions"

// New returns a chat-completions client for Hyper authorized with an API
// key or a Hyper OAuth access token. An empty apiKey sends no
// Authorization header.
func New(apiKey string) *chatcompletions.Client {
	c := &chatcompletions.Client{
		Transport: transport.Client{BaseURL: DefaultBaseURL},
		Adapter:   Adapter(),
	}
	if apiKey != "" {
		c.Transport.Auth = transport.Bearer(apiKey)
	}
	return c
}

// Adapter returns the Hyper hooks, for clients built by hand: the path
// under /v1 and the effort mapping below.
func Adapter() chatcompletions.Adapter { return chatcompletions.Adapter{Prepare: prepare} }

// efforts maps chatcompletions effort strings onto Hyper's levels. Hyper
// answers 200 to minimal and medium too, but advertises only these.
var efforts = [...]struct{ from, to string }{
	{"minimal", "low"},
	{"medium", "high"},
	{"xhigh", "max"},
}

// prepare maps reasoning effort onto Hyper's levels and its thinking
// switch, leaving a caller's own "thinking" in Request.Extra alone.
func prepare(_ context.Context, c *chatcompletions.Call) error {
	c.Path = path
	w := c.Request
	if w.ReasoningEffort == "" {
		return nil
	}
	for _, e := range efforts {
		if w.ReasoningEffort == e.from {
			w.ReasoningEffort = e.to
			break
		}
	}
	if _, ok := w.Extra["thinking"]; !ok {
		if w.Extra == nil {
			w.Extra = make(map[string]jsontext.Value, 1)
		}
		w.Extra["thinking"] = jsontext.Value("true")
		if w.ReasoningEffort == "none" {
			w.Extra["thinking"] = jsontext.Value("false")
		}
	}
	return nil
}
