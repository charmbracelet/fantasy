// Package codex runs OpenAI models through the ChatGPT Codex backend
// (chatgpt.com/backend-api/codex), which speaks the Responses API to
// ChatGPT subscribers signed in with OAuth.
//
// The backend is stricter than api.openai.com (checked live, December
// 2026): it requires stream true and store false, takes input only as a
// list, and answers 400 "Unsupported parameter" to temperature, top_p,
// user, safety_identifier and max_tool_calls. Prepare rejects those
// locally, with Param set, instead of spending a round trip. Instructions
// are optional; max_output_tokens, reasoning, include, text.format and
// web_search work. Errors come as {"detail": "..."}, sometimes with an
// OpenAI error object beside it; ChatGPT plan limits are 429
// usage_limit_reached (ErrQuota, RetryAfter until the window resets).
package codex

import (
	"context"
	"net/http"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/responses"
	"charm.land/fantasy/v2/transport"
)

// BaseURL is the Codex backend.
const BaseURL = "https://chatgpt.com/backend-api/codex"

// Originator identifies the client to the backend, which attributes usage
// by it.
const Originator = "fantasy"

// New returns a Responses client for the Codex backend authorized with an
// OAuth access token and the ChatGPT account it belongs to. Access tokens
// expire; refresh them and swap Auth, or set Auth to a refreshing
// transport.Authorizer.
func New(accessToken, accountID string) *responses.Client {
	return &responses.Client{
		Client: transport.Client{
			BaseURL: BaseURL,
			Auth:    transport.Bearer(accessToken),
			Header:  http.Header{"Chatgpt-Account-Id": {accountID}, "Originator": {Originator}},
		},
		Adapter: Adapter(),
	}
}

// Adapter returns the Codex hooks, for clients built by hand.
func Adapter() responses.Adapter { return responses.Adapter{Prepare: Prepare} }

// Prepare rejects request members the backend refuses.
func Prepare(_ context.Context, _ *fantasy.Request, w *responses.Request, _ http.Header) (string, error) {
	bad := ""
	switch {
	case w.Store != nil && *w.Store:
		bad = "store"
	case w.Temperature != nil:
		bad = "temperature"
	case w.TopP != nil:
		bad = "top_p"
	case w.User != "":
		bad = "user"
	case w.SafetyIdentifier != "":
		bad = "safety_identifier"
	case w.MaxToolCalls != 0:
		bad = "max_tool_calls"
	}
	if bad != "" {
		return "", &fantasy.Error{Kind: fantasy.ErrInvalidRequest, API: responses.API, Param: bad, Message: "the Codex backend does not accept " + bad}
	}
	return "", nil
}
