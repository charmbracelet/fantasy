// Package azure runs Azure OpenAI deployments over the v1 API,
// https://<resource>.openai.azure.com/openai/v1: Chat Completions with
// NewChatCompletions, the Responses API with NewResponses. Request.Model
// names the deployment.
//
// Both take a transport.Authorizer: APIKey for a resource key, or for
// Entra ID anything that sends a bearer token, such as transport.Bearer
// with a current token or a transport.AuthFunc that refreshes one.
package azure

import (
	"strings"

	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/api/responses"
	"charm.land/fantasy/v2/transport"
)

const (
	// EnvAPIKey is the conventional variable for the key.
	EnvAPIKey = "AZURE_OPENAI_API_KEY" //nolint:gosec // a variable name, not a credential
	// Name is the provider's name, as fantasy.Describe reports it.
	Name = "azure"
)

// NewChatCompletions returns a Chat Completions client for endpoint, which
// is a resource name, an Azure resource host or URL in any of its forms, or
// another base URL used as is (see BaseURL). A nil auth sends no
// credentials.
func NewChatCompletions(endpoint string, auth transport.Authorizer) *chatcompletions.Client {
	return &chatcompletions.Client{
		Transport: transport.Client{BaseURL: BaseURL(endpoint), Auth: auth},
		Adapter:   chatcompletions.Adapter{Name: Name},
	}
}

// NewResponses returns a Responses API client for endpoint, as
// NewChatCompletions does for Chat Completions: Azure serves that API under
// the same base URL, as OpenAI does.
func NewResponses(endpoint string, auth transport.Authorizer) *responses.Client {
	return &responses.Client{
		Transport: transport.Client{BaseURL: BaseURL(endpoint), Auth: auth},
		Adapter:   responses.Adapter{Name: Name},
	}
}

// APIKey authorizes with a resource key, sent as "Api-Key: key". An empty
// key authorizes nothing: it returns nil, so no empty header is sent.
func APIKey(key string) transport.Authorizer { return transport.Header("Api-Key", key) }

// hosts are the Azure domains whose resources serve the OpenAI v1 API.
var hosts = [...]string{".openai.azure.com", ".cognitiveservices.azure.com", ".services.ai.azure.com"}

// BaseURL maps a bare resource name ("res"), a resource host
// ("res.openai.azure.com"), or an http or https URL on any openai,
// cognitiveservices or services.ai host of resource res (with any path) to
// https://res.openai.azure.com/openai/v1; the host matches in any case,
// and its port and a query are dropped. Other endpoints are used as they
// are, without a trailing slash, with https:// added when they lack a
// scheme: a single label with a path after it ("localhost/v1", "proxy/v1")
// is a host and path, not a resource name. The scheme may be written in
// any case.
func BaseURL(endpoint string) string {
	rest, scheme := cutScheme(endpoint)
	host, _, _ := strings.Cut(rest, "/")
	res := ""
	// Only a bare label names a resource; with a path after it the
	// endpoint is a host and path, used as given.
	if !scheme && host == rest && resource(host) {
		res = host
	}
	name, _, _ := strings.Cut(host, "?")
	name, _, _ = strings.Cut(name, ":")
	name = strings.ToLower(name)
	for _, h := range hosts {
		if r, ok := strings.CutSuffix(name, h); ok && resource(r) {
			res = r
		}
	}
	switch {
	case res != "":
		return "https://" + res + ".openai.azure.com/openai/v1"
	case !scheme:
		return "https://" + strings.TrimRight(endpoint, "/")
	}
	return strings.TrimRight(endpoint, "/")
}

// cutScheme cuts an http or https scheme, which a URL may write in any
// case, and reports whether there was one.
func cutScheme(endpoint string) (rest string, scheme bool) {
	for _, s := range [...]string{"https://", "http://"} {
		if len(endpoint) >= len(s) && strings.EqualFold(endpoint[:len(s)], s) {
			return endpoint[len(s):], true
		}
	}
	return endpoint, false
}

// resource reports whether s is a resource name: letters, digits, dashes.
func resource(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return s != ""
}
