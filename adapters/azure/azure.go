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
// URL used as is (see BaseURL). An empty apiKey sends no Api-Key header.
func New(endpoint, apiKey string) *chatcompletions.Client {
	return &chatcompletions.Client{Transport: transport.Client{BaseURL: BaseURL(endpoint), Auth: auth(apiKey)}}
}

// NewResponses returns a Responses API client for endpoint, as New does
// for Chat Completions: Azure serves that API under the same base URL, as
// OpenAI does, so the client needs no adapter.
func NewResponses(endpoint, apiKey string) *responses.Client {
	return &responses.Client{Transport: transport.Client{BaseURL: BaseURL(endpoint), Auth: auth(apiKey)}}
}

// auth sends "Api-Key: apiKey"; an empty key sends no header, as the api
// packages' New("") does.
func auth(apiKey string) transport.Authorizer {
	if apiKey == "" {
		return nil
	}
	return transport.Header("Api-Key", apiKey)
}

// hosts are the Azure domains whose resources serve the OpenAI v1 API.
var hosts = [...]string{".openai.azure.com", ".cognitiveservices.azure.com", ".services.ai.azure.com"}

// BaseURL maps a bare resource name ("res"), a resource host
// ("res.openai.azure.com"), or an http or https URL on any openai,
// cognitiveservices or services.ai host of resource res (with any path) to
// https://res.openai.azure.com/openai/v1. Other endpoints are used as they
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
	for _, c := range []byte(s) {
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-') {
			return false
		}
	}
	return s != ""
}
