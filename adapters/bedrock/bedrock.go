// Package bedrock runs the Anthropic Messages API on Amazon Bedrock
// (InvokeModel). Use APIKey for Bedrock API keys; SigV4 with the AWS
// credential chain lives in the separate awsauth module.
package bedrock

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/messages"
	"charm.land/fantasy/v2/sse"
	"charm.land/fantasy/v2/transport"
)

// New returns a Messages client for Bedrock in region (empty means
// AWS_REGION, AWS_DEFAULT_REGION, then us-east-1). Model ids go in
// fantasy.Request.Model as Bedrock names them, e.g.
// "us.anthropic.claude-sonnet-4-5-20250929-v1:0" or an ARN.
func New(region string, auth transport.Authorizer) *messages.Client {
	return &messages.Client{
		Client:  transport.Client{BaseURL: BaseURL(cmp.Or(region, Region())), Auth: auth},
		Adapter: Adapter(),
	}
}

// Adapter returns the Bedrock hooks, for clients built by hand (another
// base URL, a custom http.Client).
func Adapter() messages.Adapter {
	return messages.Adapter{Prepare: Prepare, Events: events, Error: ClassifyStatus}
}

func events(body io.Reader) sse.Source { return NewDecoder(body) }

// Prepare rewrites a Messages request the way Anthropic's Bedrock SDK
// middleware does: the model and stream flag move into the path,
// anthropic_version and anthropic_beta into the body.
func Prepare(_ context.Context, w *messages.Request, h http.Header) (string, error) {
	if w.Model == "" {
		return "", &fantasy.Error{Kind: fantasy.ErrInvalidRequest, API: API, Param: "model", Message: "a Bedrock model id is required"}
	}
	path := ModelPath(w.Model, w.Stream)
	w.Model, w.Stream = "", false
	// Bedrock rejects this member (v1 never sent it there).
	if w.ToolChoice != nil {
		w.ToolChoice.DisableParallelToolUse = false
	}
	w.Extra = maps.Clone(w.Extra)
	if w.Extra == nil {
		w.Extra = make(map[string]jsontext.Value, 2)
	}
	if _, ok := w.Extra["anthropic_version"]; !ok {
		w.Extra["anthropic_version"] = jsontext.Value(`"` + Version + `"`)
	}
	if err := moveBetas(w, h); err != nil {
		return "", err
	}
	h.Del("Anthropic-Version")
	return path, nil
}

// moveBetas puts anthropic-beta header values into the body, after any
// the caller already set there.
func moveBetas(w *messages.Request, h http.Header) error {
	vals := h.Values("Anthropic-Beta")
	if len(vals) == 0 {
		return nil
	}
	h.Del("Anthropic-Beta")
	var betas []string
	if v, ok := w.Extra["anthropic_beta"]; ok {
		if err := json.Unmarshal(v, &betas); err != nil {
			return &fantasy.Error{Kind: fantasy.ErrInvalidRequest, API: API, Param: "anthropic_beta", Message: "anthropic_beta must be an array of strings", Cause: err}
		}
	}
	for _, v := range vals {
		for b := range strings.SplitSeq(v, ",") {
			if b = strings.TrimSpace(b); b != "" && !slices.Contains(betas, b) {
				betas = append(betas, b)
			}
		}
	}
	if len(betas) == 0 {
		return nil
	}
	b, err := json.Marshal(betas)
	if err != nil {
		return err
	}
	w.Extra["anthropic_beta"] = b
	return nil
}
