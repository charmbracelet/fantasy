package bedrock

import (
	"cmp"
	"os"
	"strings"

	"charm.land/fantasy/v2/transport"
)

// Name names this adapter, as fantasy.Describe reports it; errors
// report the wire API instead.
const Name = "bedrock"

// anthropicVersion is the anthropic_version Bedrock requires in the
// Messages request body.
const anthropicVersion = "bedrock-2023-05-31"

// EnvAPIKey holds a Bedrock API key; the AWS SDKs prefer it over SigV4.
// Authorize with it as transport.Bearer(os.Getenv(EnvAPIKey)).
const EnvAPIKey = "AWS_BEARER_TOKEN_BEDROCK" //nolint:gosec // a variable name, not a credential

// DefaultRegion is used when neither the caller nor the environment names one.
const DefaultRegion = "us-east-1"

// modelPath is the InvokeModel path for modelID. The id is escaped as one
// path segment, so ARNs keep their ':' and '/' inside it.
func modelPath(modelID string, stream bool) string {
	method := "/invoke"
	if stream {
		method = "/invoke-with-response-stream"
	}
	return "/model/" + escapeSegment(modelID) + method
}

// escapeSegment percent-encodes everything but RFC 3986 unreserved bytes,
// matching how the AWS SDKs encode path labels.
func escapeSegment(s string) string {
	const hex = "0123456789ABCDEF"
	n := 0
	for i := 0; i < len(s); i++ {
		if !unreserved(s[i]) {
			n++
		}
	}
	if n == 0 {
		return s
	}
	b := make([]byte, 0, len(s)+2*n)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if unreserved(c) {
			b = append(b, c)
		} else {
			b = append(b, '%', hex[c>>4], hex[c&15])
		}
	}
	return string(b)
}

func unreserved(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' ||
		c == '-' || c == '.' || c == '_' || c == '~'
}

// BaseURL is the bedrock-runtime endpoint for region, which may be empty
// (DefaultRegion then). It returns "" for a region that is not an AWS
// region name (lowercase letters, digits and dashes, with no dash at
// either end), so a request fails as ErrInvalidRequest before it is sent
// instead of reaching a host the caller did not name.
func BaseURL(region string) string {
	region = cmp.Or(region, DefaultRegion)
	if !validRegion(region) {
		return ""
	}
	domain := ".amazonaws.com"
	if strings.HasPrefix(region, "cn-") {
		domain = ".amazonaws.com.cn"
	}
	return "https://bedrock-runtime." + region + domain
}

// validRegion reports whether region is an AWS region name: non-empty,
// lowercase letters, digits and dashes, with no dash at either end. Anything
// else could move the host out of amazonaws.com ("evil.com/") or add a
// query, path or fragment to the URL.
func validRegion(region string) bool {
	if region == "" || region[0] == '-' || region[len(region)-1] == '-' {
		return false
	}
	for i := 0; i < len(region); i++ {
		if c := region[i]; (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

// Region reads AWS_REGION, then AWS_DEFAULT_REGION; empty if neither is set.
func Region() string { return cmp.Or(os.Getenv("AWS_REGION"), os.Getenv("AWS_DEFAULT_REGION")) }

// regionAuthorizer is an Authorizer that knows the region it signs for, as
// awsauth.Auth does.
type regionAuthorizer interface{ SigningRegion() string }

// regionOf resolves the constructors' region argument: the caller's, else
// the Authorizer's signing region when it exposes one, else the
// environment. BaseURL falls back to us-east-1 for an empty result.
func regionOf(region string, auth transport.Authorizer) string {
	if region != "" {
		return region
	}
	if a, ok := auth.(regionAuthorizer); ok {
		if r := a.SigningRegion(); r != "" {
			return r
		}
	}
	return Region()
}

// ProfileID prefixes a bare model id with the cross-region inference
// profile for region, as newer Claude models require. Ids that already
// carry a profile prefix, and ARNs, are returned unchanged.
func ProfileID(modelID, region string) string {
	if strings.HasPrefix(modelID, "arn:") {
		return modelID
	}
	// Only prefixes AWS documents with real profile ids; ca., in. and
	// us-gov. are named as geographies but no id uses them yet.
	for _, p := range [...]string{"us.", "eu.", "apac.", "jp.", "au.", "global."} {
		if strings.HasPrefix(modelID, p) {
			return modelID
		}
	}
	return profilePrefix(cmp.Or(region, DefaultRegion)) + "." + modelID
}

// profilePrefix follows v1's bedrock-region fix: jp and au for the
// regions that have their own profiles, global where no geography fits.
// GovCloud and Canada are sources of the us. profiles per AWS model cards.
func profilePrefix(region string) string {
	switch {
	case strings.HasPrefix(region, "us-"), strings.HasPrefix(region, "ca-"):
		return "us"
	case strings.HasPrefix(region, "eu-"):
		return "eu"
	case region == "ap-northeast-1", region == "ap-northeast-3":
		return "jp"
	case region == "ap-southeast-2", region == "ap-southeast-4":
		return "au"
	}
	return "global"
}
