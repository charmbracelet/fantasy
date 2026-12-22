// Package vertex runs models on Google Vertex AI over two wire APIs:
//
//   - NewGenerateContent: generateContent, for Gemini ("gemini-2.5-flash").
//   - NewMessages: Anthropic Messages over rawPredict, for Claude
//     ("claude-sonnet-4-5@20250929").
//
// NewGenerateContentExpress is generateContent in Vertex AI express mode,
// authorized with an API key instead of a project's OAuth token.
//
// The others take any transport.Authorizer. Vertex wants an OAuth 2.0
// access token; this package has no Google dependencies, so TokenAuth
// adapts any token source, and the optional googleauth package wraps
// Application Default Credentials:
//
//	auth, err := googleauth.Default(context.Background())
//	model := vertex.NewGenerateContent(cmp.Or(project, auth.ProjectID), "global", auth)
//
// or, with any golang.org/x/oauth2 TokenSource:
//
//	auth := vertex.TokenAuth(func(context.Context) (string, error) {
//		t, err := ts.Token()
//		if err != nil {
//			return "", err
//		}
//		return t.AccessToken, nil
//	})
//
// Errors report the wire API ("generatecontent", "messages") in
// fantasy.Error.API, never "vertex".
package vertex

import (
	"context"
	"encoding/json/jsontext"
	"maps"
	"net/http"
	"strings"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/generatecontent"
	"charm.land/fantasy/v2/api/messages"
	"charm.land/fantasy/v2/transport"
)

const (
	// Name names this adapter, as fantasy.Describe reports it;
	// errors report the wire API instead.
	Name = "vertex"
	// Scope is the OAuth scope Vertex AI tokens need.
	Scope = "https://www.googleapis.com/auth/cloud-platform"
	// geminiVersion is the generateContent API version, as the genai SDK
	// uses on Vertex; v1 lags it on fields like responseJsonSchema.
	geminiVersion = "v1beta1"
	// anthropicVersion goes in the body as anthropic_version.
	anthropicVersion = "vertex-2023-10-16"
)

// TokenFunc returns a current OAuth 2.0 access token. It is called once
// per request, so it should cache (oauth2.ReuseTokenSource does).
type TokenFunc func(ctx context.Context) (string, error)

// TokenAuth authorizes with "Authorization: Bearer <token>".
func TokenAuth(token TokenFunc) transport.Authorizer {
	return transport.AuthFunc(func(ctx context.Context, req *http.Request, _ []byte) error {
		t, err := token(ctx)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+t)
		return nil
	})
}

// BaseURL is the Vertex AI host for location: global and the us/eu
// multi-regions have their own hosts, the rest are regional. It returns ""
// for a location that is not a location name (lowercase letters, digits
// and dashes, with no dash at either end), so a request fails as
// ErrInvalidRequest instead of reaching a host the caller did not name.
func BaseURL(location string) string {
	if !validLocation(location) {
		return ""
	}
	switch location {
	case "", "global":
		return "https://aiplatform.googleapis.com"
	case "us", "eu":
		return "https://aiplatform." + location + ".rep.googleapis.com"
	}
	return "https://" + location + "-aiplatform.googleapis.com"
}

// validLocation reports whether location is a Vertex location name:
// lowercase letters, digits and dashes, with no dash at either end. Empty
// is valid and means global, as BaseURL and prefix treat it.
func validLocation(location string) bool {
	if location == "" {
		return true
	}
	if location[0] == '-' || location[len(location)-1] == '-' {
		return false
	}
	for i := 0; i < len(location); i++ {
		if c := location[i]; !('a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

// validProject reports whether project can be a path segment of a Vertex
// resource name: non-empty, with no path separator, query or fragment
// delimiter, percent escape, "..", whitespace, control byte or non-ASCII
// byte. Any of those could move the request to another resource or host
// ("p/../q") or change how the URL parses.
func validProject(project string) bool {
	if project == "" || strings.Contains(project, "..") || strings.ContainsAny(project, `/\?#%`) {
		return false
	}
	for i := 0; i < len(project); i++ {
		if c := project[i]; c <= 0x20 || c >= 0x7f {
			return false
		}
	}
	return true
}

// NewGenerateContent returns a generateContent client for project and
// location. A model id that does not already name a resource needs the
// project: with an empty project such a request fails as ErrInvalidRequest
// (Param "project") rather than switching to express mode, which
// NewGenerateContentExpress selects. A Request.Model that is a full
// resource name, "projects/q/locations/us-central1/endpoints/123", is
// used as is and needs no project.
func NewGenerateContent(project, location string, auth transport.Authorizer) *generatecontent.Client {
	return &generatecontent.Client{
		Transport: transport.Client{BaseURL: BaseURL(location), Auth: auth},
		Adapter:   GenerateContentAdapter(project, location),
	}
}

// NewMessages returns a Messages client for project and location. As
// with NewGenerateContent, a model id that is not a full "projects/..."
// resource name needs the project: with an empty one the request fails as
// ErrInvalidRequest (Param "project").
func NewMessages(project, location string, auth transport.Authorizer) *messages.Client {
	return &messages.Client{
		Transport: transport.Client{BaseURL: BaseURL(location), Auth: auth},
		Adapter:   MessagesAdapter(project, location),
	}
}

// NewGenerateContentExpress returns a generateContent client for Vertex
// AI express mode: an API key sent as x-goog-api-key (as genai does), the
// global host and no project in the path. Express mode serves Google's
// models only; projectless Anthropic paths are not routed. An empty apiKey
// sends no x-goog-api-key header.
func NewGenerateContentExpress(apiKey string) *generatecontent.Client {
	return &generatecontent.Client{
		Transport: transport.Client{BaseURL: BaseURL("global"), Auth: transport.Header("x-goog-api-key", apiKey)},
		Adapter:   generateContentAdapter("", "", true),
	}
}

// GenerateContentAdapter returns the Vertex hooks for generateContent, for
// clients built by hand (a private endpoint, a custom http.Client). As
// with NewGenerateContent, a model id that is not a full "projects/..."
// resource name needs the project: with an empty one the request fails as
// ErrInvalidRequest (Param "project"), never as express mode, which only
// NewGenerateContentExpress builds. Errors share the Gemini API's
// google.rpc.Status body, so the default classifier applies.
func GenerateContentAdapter(project, location string) generatecontent.Adapter {
	return generateContentAdapter(project, location, false)
}

// generateContentAdapter builds the hooks; express leaves the project out
// of the model path.
func generateContentAdapter(project, location string, express bool) generatecontent.Adapter {
	return generatecontent.Adapter{Name: Name, Prepare: func(_ context.Context, c *generatecontent.Call) error {
		w := c.Request
		name, err := resource(generatecontent.API, project, location, "google", w.Model, express)
		if err != nil {
			return err
		}
		// Gemini 3 issues ids and takes them back (checked live); v1 found
		// Vertex answering 400 to ids before that, so older models and
		// unversioned endpoints get them stripped and pair by order and name.
		if generation(w.Model) < 3 {
			for i := range w.Contents {
				for j := range w.Contents[i].Parts {
					p := &w.Contents[i].Parts[j]
					if p.FunctionCall != nil {
						p.FunctionCall.ID = ""
					}
					if p.FunctionResponse != nil {
						p.FunctionResponse.ID = ""
					}
				}
			}
		}
		w.CachedContent = cacheName(project, location, w.CachedContent)
		c.Path = "/" + geminiVersion + "/" + name + ":streamGenerateContent?alt=sse"
		return nil
	}}
}

// generation is the major version in a gemini-N model id (resource
// prefixes allowed), 0 if none. The unversioned -latest aliases point at
// the Gemini 3 line.
func generation(model string) int {
	m := strings.ToLower(model[strings.LastIndexByte(model, '/')+1:])
	rest, ok := strings.CutPrefix(m, "gemini-")
	if !ok {
		return 0
	}
	n := 0
	for i := 0; i < len(rest) && rest[i] >= '0' && rest[i] <= '9'; i++ {
		n = n*10 + int(rest[i]-'0')
	}
	if n == 0 && strings.HasSuffix(m, "-latest") {
		return 3
	}
	return n
}

// MessagesAdapter returns the Vertex hooks for Messages. Like Anthropic's
// Vertex SDK middleware, it moves the model into the path, removes any
// model member and adds anthropic_version to the body; anthropic-beta stays
// a header, which Vertex reads. As with NewMessages, a model id that is not
// a full "projects/..." resource name needs the project.
func MessagesAdapter(project, location string) messages.Adapter {
	return messages.Adapter{Name: Name, Error: anthropicError, Prepare: func(_ context.Context, c *messages.Call) error {
		w := c.Request
		name, err := resource(messages.API, project, location, "anthropic", w.Model, false)
		if err != nil {
			return err
		}
		method := ":rawPredict"
		if w.Stream {
			method = ":streamRawPredict"
		}
		w.Model = ""
		// The caller's map comes from fantasy.Request.Extra; the SDK drops
		// model from the final body whatever set it.
		w.Extra = maps.Clone(w.Extra)
		if w.Extra == nil {
			w.Extra = make(map[string]jsontext.Value, 1)
		}
		delete(w.Extra, "model")
		if _, ok := w.Extra["anthropic_version"]; !ok {
			w.Extra["anthropic_version"] = jsontext.Value(`"` + anthropicVersion + `"`)
		}
		c.Path = "/v1/" + name + method
		return nil
	}}
}

// resource is the model's resource name, resolved as genai's tModel and
// tModelFullName do: "projects/..." as given, "publishers/..." under the
// project, "models/x" and a bare id under publisher, and "pub/x" as
// publishers/pub/models/x. Express mode leaves the project out and keeps
// "models/x" as given.
func resource(api, project, location, publisher, model string, express bool) (string, error) {
	switch {
	case model == "":
		return "", invalid(api, "model", "a model is required")
	case strings.ContainsAny(model, "?&#%") || strings.Contains(model, ".."):
		return "", invalid(api, "model", "invalid model "+model)
	}
	if !express {
		// A full "projects/..." resource name needs no project, but one given
		// beside it is still checked.
		if project == "" && !strings.HasPrefix(model, "projects/") {
			return "", invalid(api, "project", "a Google Cloud project is required")
		}
		if project != "" && !validProject(project) {
			return "", invalid(api, "project", "invalid project "+project)
		}
	}
	if !validLocation(location) {
		return "", invalid(api, "location", "invalid location "+location)
	}
	if strings.HasPrefix(model, "projects/") {
		return model, nil
	}
	switch {
	case strings.HasPrefix(model, "publishers/"):
	case strings.HasPrefix(model, "models/"):
		if !express { // genai keeps models/x when there is no project
			model = "publishers/" + publisher + "/" + model
		}
	case strings.Contains(model, "/"):
		pub, id, _ := strings.Cut(model, "/")
		model = "publishers/" + pub + "/models/" + id
	default:
		model = "publishers/" + publisher + "/models/" + model
	}
	if express {
		return model, nil
	}
	return prefix(project, location) + model, nil
}

func prefix(project, location string) string {
	if location == "" {
		location = "global"
	}
	return "projects/" + project + "/locations/" + location + "/"
}

// cacheName expands a cachedContent name under the project, as genai's
// tResourceName does on Vertex; full and unrecognized names pass as given.
func cacheName(project, location, name string) string {
	switch {
	case name == "" || strings.HasPrefix(name, "projects/"):
		return name
	case project == "": // express mode
		if !strings.Contains(name, "/") {
			return "cachedContents/" + name
		}
		return name
	case strings.HasPrefix(name, "locations/"):
		return "projects/" + project + "/" + name
	case strings.HasPrefix(name, "cachedContents/"):
		return prefix(project, location) + name
	case !strings.Contains(name, "/"):
		return prefix(project, location) + "cachedContents/" + name
	}
	return name
}

func invalid(api, param, msg string) error {
	return &fantasy.Error{Kind: fantasy.ErrInvalidRequest, API: api, Param: param, Message: msg}
}
