// Package hyper runs models through Charm Hyper, Charm's model gateway
// and the default provider of Crush.
//
// Hyper speaks OpenAI chat completions at /v1/chat/completions, which is
// what Crush uses and what New returns. It also answers /v1/messages and
// /v1/responses (checked live, December 2026); Crush does not use them, so
// this package does not wrap them, but a messages.Client or
// responses.Client with BaseURL set to BaseURL+"/v1" reaches them.
//
// Hyper's wire differs from OpenAI's in a few ways (checked live):
//   - Reasoning models ignore max_tokens; only non-reasoning models stop
//     with finish_reason "length".
//   - Effort levels are low, high and max; Prepare sends EffortMax as
//     "max" instead of "xhigh", and pairs any effort with Hyper's
//     "thinking" switch, which some models (qwen3.8-flash) need to turn
//     reasoning off.
//   - usage carries cost {"usd", "hypercredits"}, which fantasy.Usage does
//     not model yet; the balance is at GET /v1/credits.
//   - Prism models (prism, prism-core, prism-flash) route each request to
//     another model and name it in response headers; see Prism.
//
// Errors are OpenAI-shaped: 401 authentication_error (ErrAuth), 404
// "model not found" (ErrNotFound), 500 server_error (ErrTransient). Running
// out of credits maps to ErrQuota through status 402 or the message.
package hyper

import (
	"context"
	"encoding/json/jsontext"
	"net/http"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/transport"
)

// BaseURL is the production gateway. Point Client.BaseURL elsewhere for
// another deployment; Crush reads it from HYPER_URL.
const BaseURL = "https://hyper.charm.land"

// Path is where chat completions are POSTed, relative to BaseURL.
const Path = "/v1/chat/completions"

// New returns a chat-completions client for Hyper authorized with an API
// key or a Hyper OAuth access token.
func New(apiKey string) *chatcompletions.Client {
	return &chatcompletions.Client{
		Client:  transport.Client{BaseURL: BaseURL, Auth: transport.Bearer(apiKey)},
		Adapter: Adapter(),
	}
}

// Adapter returns the Hyper hooks, for clients built by hand.
func Adapter() chatcompletions.Adapter { return chatcompletions.Adapter{Prepare: Prepare} }

// Prepare maps reasoning effort onto Hyper's levels and its thinking
// switch, leaving a caller's own "thinking" in Request.Extra alone.
func Prepare(_ context.Context, _ *fantasy.Request, w *chatcompletions.Request, _ http.Header) (string, error) {
	if w.ReasoningEffort == "" {
		return Path, nil
	}
	if w.ReasoningEffort == "xhigh" {
		w.ReasoningEffort = "max"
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
	return Path, nil
}
