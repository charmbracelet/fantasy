// Package azure runs Azure OpenAI deployments over the v1 API,
// https://<resource>.openai.azure.com/openai/v1, authorized with an
// Api-Key header: Chat Completions with New, the Responses API with
// NewResponses. Request.Model names the deployment.
package azure

import (
	"strings"

	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/api/responses"
	"charm.land/fantasy/v2/transport"
)

const (
	// EnvAPIKey is the conventional variable for the key.
	EnvAPIKey = "AZURE_OPENAI_API_KEY"
	// Name is the provider's name.
	Name = "azure"
)

// New returns a Chat Completions client for endpoint, which is a resource
// name, an Azure resource host or URL in any of its forms, or another base
// URL used as is (see BaseURL).
func New(endpoint, apiKey string) *chatcompletions.Client {
	return &chatcompletions.Client{Transport: transport.Client{BaseURL: BaseURL(endpoint), Auth: auth(apiKey)}}
}

// NewResponses returns a Responses API client for endpoint, as New does
// for Chat Completions: Azure serves that API under the same base URL, as
// OpenAI does, so the client needs no adapter.
func NewResponses(endpoint, apiKey string) *responses.Client {
	return &responses.Client{Transport: transport.Client{BaseURL: BaseURL(endpoint), Auth: auth(apiKey)}}
}

func auth(apiKey string) transport.Authorizer { return transport.Header("Api-Key", apiKey) }

// hosts are the Azure domains whose resources serve the OpenAI v1 API.
var hosts = [...]string{".openai.azure.com", ".cognitiveservices.azure.com", ".services.ai.azure.com"}

// BaseURL maps "res", "res.openai.azure.com", "res/" (a resource name with
// any path after it), or an http or https URL on any openai,
// cognitiveservices or services.ai host of resource res (with any path) to
// https://res.openai.azure.com/openai/v1. Other endpoints are used as they
// are, without a trailing slash, with https:// added when they lack a
// scheme.
func BaseURL(endpoint string) string {
	rest, scheme := strings.CutPrefix(endpoint, "https://")
	if !scheme {
		rest, scheme = strings.CutPrefix(endpoint, "http://")
	}
	host, _, _ := strings.Cut(rest, "/")
	res := ""
	// A resource name with a path after it ("res-1/", "res-1/openai/v1")
	// names the resource too; the host check must not require the whole
	// endpoint.
	if !scheme && resource(host) {
		res = host
	}
	for _, h := range hosts {
		if r, ok := strings.CutSuffix(host, h); ok && resource(r) {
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

// resource reports whether s is a resource name: letters, digits, dashes.
func resource(s string) bool {
	for _, c := range []byte(s) {
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-') {
			return false
		}
	}
	return s != ""
}
