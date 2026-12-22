package bedrock

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/api/converse"
	"charm.land/fantasy/v2/transport"
)

func TestModelPath(t *testing.T) {
	tests := []struct {
		id     string
		stream bool
		want   string
	}{
		{"us.anthropic.claude-haiku-4-5-20251001-v1:0", true, "/model/us.anthropic.claude-haiku-4-5-20251001-v1%3A0/invoke-with-response-stream"},
		{"anthropic.claude-3-haiku-20240307-v1:0", false, "/model/anthropic.claude-3-haiku-20240307-v1%3A0/invoke"},
		{"arn:aws:bedrock:us-east-1:123456789012:inference-profile/us.anthropic.claude-sonnet-4-5", true,
			"/model/arn%3Aaws%3Abedrock%3Aus-east-1%3A123456789012%3Ainference-profile%2Fus.anthropic.claude-sonnet-4-5/invoke-with-response-stream"},
		{"a b+c?d#e%f", false, "/model/a%20b%2Bc%3Fd%23e%25f/invoke"},
	}
	for _, tt := range tests {
		got := modelPath(tt.id, tt.stream)
		if got != tt.want {
			t.Errorf("modelPath(%q) = %q, want %q", tt.id, got, tt.want)
		}
		// The escaped path must survive net/http untouched, or SigV4 breaks.
		req, err := http.NewRequest("POST", BaseURL("us-east-1")+got, nil)
		if err != nil {
			t.Fatal(err)
		}
		if req.URL.EscapedPath() != tt.want {
			t.Errorf("EscapedPath %q, want %q", req.URL.EscapedPath(), tt.want)
		}
	}
	// Matches the URL v1 recorded.
	const recorded = "https://bedrock-runtime.us-east-1.amazonaws.com/model/us.anthropic.claude-haiku-4-5-20251001-v1%3A0/invoke-with-response-stream"
	if got := BaseURL("") + modelPath("us.anthropic.claude-haiku-4-5-20251001-v1:0", true); got != recorded {
		t.Errorf("got %s", got)
	}
}

func TestBaseURL(t *testing.T) {
	for region, want := range map[string]string{
		"":           "https://bedrock-runtime.us-east-1.amazonaws.com",
		"eu-west-1":  "https://bedrock-runtime.eu-west-1.amazonaws.com",
		"cn-north-1": "https://bedrock-runtime.cn-north-1.amazonaws.com.cn",
	} {
		if got := BaseURL(region); got != want {
			t.Errorf("BaseURL(%q) = %q", region, got)
		}
	}
}

// TestBaseURLRejectsInvalidRegion: a region that is not an AWS region name
// must not become part of a host or URL. Before, BaseURL("evil.com/")
// returned https://bedrock-runtime.evil.com/.amazonaws.com, and
// "us-east-1?x=" added a query to the URL.
func TestBaseURLRejectsInvalidRegion(t *testing.T) {
	for _, region := range []string{
		"evil.com/", "us-east-1?x=", "us-east-1#x", "us-east-1%2F", "us-east-1\\x",
		"-us-east-1", "us-east-1-", "US-EAST-1", "us east-1", "us_east-1", "us-east-1\n",
	} {
		if got := BaseURL(region); got != "" {
			t.Errorf("BaseURL(%q) = %q, want \"\"", region, got)
		}
	}
}

// TestInvalidRegionFailsBeforeSend: a constructor given an invalid region
// fails the request as ErrInvalidRequest before anything is sent, rather
// than sending it (with its credentials) to a host built from the region.
func TestInvalidRegionFailsBeforeSend(t *testing.T) {
	for _, region := range []string{"evil.com/", "us-east-1?x="} {
		sent := false
		c := NewMessages(region, transport.Bearer("k"))
		c.Transport.HTTP = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			sent = true
			return nil, errors.New("sent")
		})}
		_, err := fantasy.Generate(t.Context(), c, &fantasy.Request{Model: "m", MaxTokens: 1, Messages: []fantasy.Message{fantasy.User("hi")}})
		fe, ok := errors.AsType[*fantasy.Error](err)
		if !ok || fe.Kind != fantasy.ErrInvalidRequest || sent {
			t.Errorf("BaseURL(%q): sent %v, err %v", region, sent, err)
		}
	}
}

func TestRegion(t *testing.T) {
	t.Setenv("AWS_REGION", "")
	t.Setenv("AWS_DEFAULT_REGION", "")
	if Region() != "" {
		t.Fatal(Region())
	}
	t.Setenv("AWS_DEFAULT_REGION", "eu-west-1")
	if Region() != "eu-west-1" {
		t.Fatal(Region())
	}
	t.Setenv("AWS_REGION", "us-west-2")
	if Region() != "us-west-2" {
		t.Fatal(Region())
	}
}

func TestProfileID(t *testing.T) {
	const m = "anthropic.claude-sonnet-4-5-20250929-v1:0"
	tests := []struct{ id, region, want string }{
		{m, "", "us." + m},
		{m, "us-west-2", "us." + m},
		{m, "ca-central-1", "us." + m},
		{m, "us-gov-west-1", "us." + m},
		{m, "ap-northeast-3", "jp." + m},
		{m, "ap-southeast-4", "au." + m},
		{m, "eu-central-1", "eu." + m},
		{m, "ap-northeast-1", "jp." + m},
		{m, "ap-southeast-2", "au." + m},
		{m, "ap-south-1", "global." + m},
		{m, "sa-east-1", "global." + m},
		{"global." + m, "us-east-1", "global." + m},
		{"apac." + m, "us-east-1", "apac." + m},
		{"eu." + m, "us-east-1", "eu." + m},
		{"arn:aws:bedrock:us-east-1:1:inference-profile/x", "eu-west-1", "arn:aws:bedrock:us-east-1:1:inference-profile/x"},
	}
	for _, tt := range tests {
		if got := ProfileID(tt.id, tt.region); got != tt.want {
			t.Errorf("ProfileID(%q, %q) = %q, want %q", tt.id, tt.region, got, tt.want)
		}
	}
}

func TestAPIKey(t *testing.T) {
	req, _ := http.NewRequest("POST", "https://x", nil)
	if err := transport.Bearer("k").Authorize(context.Background(), req, nil); err != nil {
		t.Fatal(err)
	}
	if req.Header.Get("Authorization") != "Bearer k" {
		t.Fatal(req.Header)
	}
}

func TestClassifyStatus(t *testing.T) {
	tests := []struct {
		status int
		header string
		body   string
		kind   fantasy.ErrorKind
		code   string
		msg    string
	}{
		{429, "ThrottlingException:http://internal.amazon.com/coral/com.amazon.bedrock/", `{"message":"Too many tokens"}`, fantasy.ErrRateLimit, "ThrottlingException", "Too many tokens"},
		{400, "ValidationException", `{"message":"prompt is too long: 200001 tokens > 200000 maximum"}`, fantasy.ErrContextOverflow, "ValidationException", "prompt is too long: 200001 tokens > 200000 maximum"},
		{400, "ValidationException", `{"message":"The model returned the following errors: input length and max_tokens exceed context limit: 190000 + 32000 > 200000"}`, fantasy.ErrContextOverflow, "ValidationException", "The model returned the following errors: input length and max_tokens exceed context limit: 190000 + 32000 > 200000"},
		{400, "", `{"message":"input length and max_tokens exceed context limit: 190000 + 32000 > 200000"}`, fantasy.ErrContextOverflow, "", "input length and max_tokens exceed context limit: 190000 + 32000 > 200000"},
		{400, "ValidationException", `{"message":"max_tokens must be positive"}`, fantasy.ErrInvalidRequest, "ValidationException", "max_tokens must be positive"},
		{424, "ModelErrorException:http://internal.amazon.com/coral/com.amazon.bedrock/", `{"message":"The model returned an error","originalStatusCode":500}`, fantasy.ErrTransient, "ModelErrorException", "The model returned an error"},
		{403, "", `{"Message":"Invalid API Key format"}`, fantasy.ErrAuth, "", "Invalid API Key format"},
		{404, "ResourceNotFoundException", `{"message":"no model"}`, fantasy.ErrNotFound, "ResourceNotFoundException", "no model"},
		{503, "ServiceUnavailableException", `{"message":"busy"}`, fantasy.ErrOverloaded, "ServiceUnavailableException", "busy"},
		{400, "", `{"__type":"com.amazon#AccessDeniedException","message":"no"}`, fantasy.ErrAuth, "com.amazon#AccessDeniedException", "no"},
		{500, "", `not json`, fantasy.ErrTransient, "", "Internal Server Error"},
	}
	for _, tt := range tests {
		h := http.Header{}
		if tt.header != "" {
			h.Set("X-Amzn-ErrorType", tt.header)
		}
		h.Set("X-Amzn-RequestId", "rid")
		fe := classifyStatus(&transport.StatusError{Status: tt.status, Header: h, Body: []byte(tt.body)}, converse.API)
		if fe.Kind != tt.kind || fe.Code != tt.code || fe.Message != tt.msg || fe.RequestID != "rid" || fe.API != converse.API {
			t.Errorf("%d %s: got kind %v code %q msg %q rid %q", tt.status, tt.header, fe.Kind, fe.Code, fe.Message, fe.RequestID)
		}
	}
}
