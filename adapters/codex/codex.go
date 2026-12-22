// Package codex runs OpenAI models through the ChatGPT Codex backend
// (chatgpt.com/backend-api/codex), which speaks the Responses API to
// ChatGPT subscribers signed in with OAuth.
//
// The backend is stricter than api.openai.com (checked live, December
// 2026): it requires stream true and store false, takes input only as a
// list, and answers 400 "Unsupported parameter" to temperature, top_p,
// user, safety_identifier and max_tool_calls. The adapter drops those
// silently, from Options.Extra too (as it does an Extra stream), so one
// request works against both hosts; a request that asks
// for store true is rejected locally with Param "store", since dropping it
// would lose the persistence the caller asked for. Instructions are
// optional; max_output_tokens, reasoning, include, text.format and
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

// Name names this adapter, as fantasy.Describe reports it; errors
// report the wire API ("responses") instead.
const Name = "codex"

// DefaultBaseURL is the Codex backend.
const DefaultBaseURL = "https://chatgpt.com/backend-api/codex"

// DefaultOriginator identifies the client to the backend, which
// attributes usage by it. Replace it with
// c.Transport.Header.Set("Originator", name).
const DefaultOriginator = "fantasy"

// Config is the Codex backend credential: an OAuth access token and the
// ChatGPT account it belongs to. The account ID is a routing header that
// travels with the token.
type Config struct {
	// AccessToken is the ChatGPT OAuth access token. Access tokens expire;
	// refresh them and swap Transport.Auth, or set it to a refreshing
	// transport.Authorizer.
	AccessToken string
	// AccountID is the ChatGPT account the token belongs to, sent as
	// ChatGPT-Account-Id.
	AccountID string
}

// New returns a Responses client for the Codex backend authorized with
// o.AccessToken and the ChatGPT account o.AccountID it belongs to. A zero
// Config produces a client without credentials: it sends no Authorization
// and no Chatgpt-Account-Id header, only Originator, so every request
// fails on the server with an auth error. Access tokens expire; refresh
// them and swap Transport.Auth, or set it to a refreshing
// transport.Authorizer.
func New(o Config) *responses.Client {
	h := http.Header{"Originator": {DefaultOriginator}}
	if o.AccountID != "" {
		h.Set("Chatgpt-Account-Id", o.AccountID)
	}
	c := &responses.Client{
		Transport: transport.Client{BaseURL: DefaultBaseURL, Header: h, Auth: transport.Bearer(o.AccessToken)},
		Adapter:   Adapter(),
	}
	return c
}

// Adapter returns the Codex hooks, for clients built by hand.
func Adapter() responses.Adapter { return responses.Adapter{Name: Name, Prepare: prepare} }

// prepare drops the members the backend refuses and forces store false.
func prepare(_ context.Context, c *responses.Call) error {
	w := c.Request
	if w.Store != nil && *w.Store {
		return &fantasy.Error{Kind: fantasy.ErrInvalidRequest, API: responses.API, Param: "store", Message: "the Codex backend does not accept store true"}
	}
	no := false
	w.Store = &no
	w.Temperature, w.TopP = nil, nil
	w.User, w.SafetyIdentifier, w.MaxToolCalls = "", "", 0
	// An Extra member replaces the modeled one, so it would undo the above
	// or turn off streaming.
	for _, k := range [...]string{"temperature", "top_p", "user", "safety_identifier", "max_tool_calls", "stream", "store"} {
		delete(w.Extra, k)
	}
	return nil
}
