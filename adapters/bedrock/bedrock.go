// Package bedrock runs models on Amazon Bedrock over two wire APIs:
//
//   - New: Anthropic Messages over InvokeModel, for Claude models
//     ("us.anthropic.claude-sonnet-4-5-20250929-v1:0", inference profile
//     ARNs).
//   - NewChat: Chat Completions on the OpenAI-compatible endpoint, for
//     openai.gpt-oss-20b-1:0, openai.gpt-oss-120b-1:0 and qwen.qwen3-32b-v1:0.
//
// Other Bedrock models (Llama, Nova, DeepSeek, Mistral) answer only the
// Converse API, which this package does not speak: the chat endpoint
// rejects them with ErrNotFound or ErrInvalidRequest.
//
// Use APIKey for Bedrock API keys; SigV4 with the AWS credential chain
// lives in the separate awsauth module and works with both clients.
package bedrock

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/jsontext"
	"errors"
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
func Prepare(_ context.Context, _ *fantasy.Request, w *messages.Request, h http.Header) (string, error) {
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
		var err error
		if betas, err = stringArray(v); err != nil {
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
	b := []byte{'['}
	for i, s := range betas {
		if i > 0 {
			b = append(b, ',')
		}
		b, _ = jsontext.AppendQuote(b, s) // header values are valid UTF-8 or mangled like the body
	}
	w.Extra["anthropic_beta"] = append(b, ']')
	return nil
}

// stringArray decodes a JSON array of strings (or null) by hand, matching
// json.Unmarshal into []string, including rejecting trailing data; this
// package avoids encoding/json/v2, whose init alone costs ~270 KiB.
func stringArray(v jsontext.Value) ([]string, error) {
	d := jsontext.NewDecoder(bytes.NewReader(v))
	t, err := d.ReadToken()
	if err != nil {
		return nil, err
	}
	var out []string
	switch t.Kind() {
	case 'n':
	case '[':
		for d.PeekKind() != ']' {
			t, err := d.ReadToken()
			if err != nil {
				return nil, err
			}
			switch t.Kind() {
			case '"':
				out = append(out, t.String())
			case 'n':
				out = append(out, "") // as json.Unmarshal into []string does
			default:
				return nil, errors.New("not a string")
			}
		}
		if _, err := d.ReadToken(); err != nil {
			return nil, err
		}
	default:
		return nil, errors.New("not an array")
	}
	if _, err := d.ReadToken(); err != io.EOF {
		return nil, errors.New("trailing data after the array")
	}
	return out, nil
}
