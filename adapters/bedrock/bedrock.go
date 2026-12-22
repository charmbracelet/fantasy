// Package bedrock runs models on Amazon Bedrock over four wire APIs:
//
//   - NewMessages: Anthropic Messages over InvokeModel, for Claude models
//     ("us.anthropic.claude-sonnet-4-5-20250929-v1:0", inference profile
//     ARNs).
//   - NewConverse: the Converse API, which serves every Bedrock chat model
//     (Claude, Nova, Llama, Mistral, DeepSeek, ...) with one request shape.
//   - NewChatCompletions: Chat Completions on the OpenAI-compatible
//     endpoint, for openai.gpt-oss-20b-1:0, openai.gpt-oss-120b-1:0 and
//     qwen.qwen3-32b-v1:0.
//   - NewResponses: the Responses API on the same endpoint, for OpenAI's
//     GPT models through inference profiles.
//
// Every constructor takes a transport.Authorizer. A Bedrock API key (the
// AWS_BEARER_TOKEN_BEDROCK variable) is transport.Bearer(key); SigV4 with
// the AWS credential chain lives in the optional awsauth package, which
// also picks up the key. Errors report the wire API ("messages",
// "converse", ...) in fantasy.Error.API, never "bedrock".
//
// A constructor's region may be empty: it is then the Authorizer's signing
// region when the Authorizer exposes one, as awsauth.Auth does, else
// AWS_REGION, then AWS_DEFAULT_REGION, then us-east-1 (regionOf in
// path.go). An explicit region must match the region the Authorizer signs
// for: the request goes to region's host while the signature covers the
// Authorizer's region, and Bedrock rejects the mismatch.
package bedrock

import (
	"bytes"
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

// NewMessages returns a Messages client for Bedrock in region, which may
// be empty (see the package doc). Model ids go in fantasy.Request.Model as
// Bedrock names them, e.g. "us.anthropic.claude-sonnet-4-5-20250929-v1:0"
// or an ARN.
func NewMessages(region string, auth transport.Authorizer) *messages.Client {
	return &messages.Client{
		Transport: transport.Client{BaseURL: BaseURL(regionOf(region, auth)), Auth: auth},
		Adapter:   MessagesAdapter(),
	}
}

// MessagesAdapter returns the Bedrock hooks for a messages.Client built by
// hand (another base URL, a custom http.Client): InvokeModel paths and
// body, eventstream framing and AWS error classification.
func MessagesAdapter() messages.Adapter {
	return messages.Adapter{Name: Name, Prepare: prepare, Events: messagesEvents, Error: messagesStatus}
}

func messagesEvents(resp *http.Response) sse.Source {
	return newDecoder(resp.Body, messages.API)
}

func messagesStatus(se *transport.StatusError) error { return classifyStatus(se, messages.API) }

// prepare rewrites a Messages request the way Anthropic's Bedrock SDK
// middleware does: the model and stream flag move into the path,
// anthropic_version and anthropic_beta into the body.
func prepare(_ context.Context, c *messages.Call) error {
	w, h := c.Request, c.Header
	if w.Model == "" {
		return invalid(messages.API, "model", "a Bedrock model id is required")
	}
	c.Path = modelPath(w.Model, w.Stream)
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
		w.Extra["anthropic_version"] = jsontext.Value(`"` + anthropicVersion + `"`)
	}
	if err := moveBetas(w, h); err != nil {
		return err
	}
	h.Del("Anthropic-Version")
	return nil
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
			fe := invalid(messages.API, "anthropic_beta", "anthropic_beta must be an array of strings")
			fe.Cause = err
			return fe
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

func invalid(api, param, msg string) *fantasy.Error {
	return &fantasy.Error{Kind: fantasy.ErrInvalidRequest, API: api, Param: param, Message: msg}
}
