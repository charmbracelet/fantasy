// Package azure runs Azure OpenAI deployments over the v1 Chat Completions
// endpoint, https://<resource>.openai.azure.com/openai/v1, authorized with
// an Api-Key header. Request.Model names the deployment.
package azure

import (
	"strings"

	"charm.land/fantasy/v2/api/chatcompletions"
	"charm.land/fantasy/v2/transport"
)

// EnvAPIKey is the conventional variable for the key.
const EnvAPIKey = "AZURE_OPENAI_API_KEY"

// New returns a client for endpoint, which is a resource name, an Azure
// resource host or URL in any of its forms, or another base URL used as
// is (see BaseURL).
func New(endpoint, apiKey string) *chatcompletions.Client {
	return &chatcompletions.Client{Client: transport.Client{BaseURL: BaseURL(endpoint), Auth: transport.Header("Api-Key", apiKey)}}
}

// hosts are the Azure domains whose resources serve the OpenAI v1 API.
var hosts = [...]string{".openai.azure.com", ".cognitiveservices.azure.com", ".services.ai.azure.com"}

// BaseURL maps "res", "res.openai.azure.com", or an https URL on any
// openai, cognitiveservices or services.ai host of resource res (with any
// path) to https://res.openai.azure.com/openai/v1. Other endpoints are
// used as they are, with https:// added when they lack a scheme.
func BaseURL(endpoint string) string {
	rest, scheme := strings.CutPrefix(endpoint, "https://")
	if !scheme {
		rest, scheme = strings.CutPrefix(endpoint, "http://")
	}
	host, _, _ := strings.Cut(rest, "/")
	res := ""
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
		return "https://" + strings.TrimSuffix(endpoint, "/")
	}
	return strings.TrimSuffix(endpoint, "/")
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
