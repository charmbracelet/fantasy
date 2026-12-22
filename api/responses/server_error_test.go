package responses

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
)

func TestEncodeErrorKinds(t *testing.T) {
	for _, tc := range []struct {
		kind   fantasy.ErrorKind
		status int
		typ    string
		code   string
		msg    string // the message the wire carries; "" keeps the provider's
	}{
		{fantasy.ErrUnknown, 500, "server_error", "server_error", "upstream request failed"},
		{fantasy.ErrAuth, 401, "invalid_request_error", "invalid_api_key", "auth error"},
		{fantasy.ErrRateLimit, 429, "rate_limit_exceeded", "rate_limit_exceeded", ""},
		{fantasy.ErrQuota, 429, "insufficient_quota", "insufficient_quota", "quota error"},
		{fantasy.ErrOverloaded, 503, "server_error", "server_is_overloaded", "overloaded error"},
		{fantasy.ErrTransient, 500, "server_error", "server_error", "upstream request failed"},
		{fantasy.ErrContextOverflow, 400, "invalid_request_error", "context_length_exceeded", ""},
		{fantasy.ErrInvalidRequest, 400, "invalid_request_error", "invalid_request_error", ""},
		{fantasy.ErrNotFound, 404, "invalid_request_error", "not_found_error", "not found error"},
		{fantasy.ErrContentFilter, 400, "invalid_request_error", "content_filter", ""},
		{fantasy.ErrReasoningRejected, 400, "invalid_request_error", "invalid_encrypted_content", ""},
		{fantasy.ErrCanceled, 499, "canceled", "canceled", "request canceled"},
	} {
		t.Run(tc.kind.String(), func(t *testing.T) {
			err := fmt.Errorf("gateway: %w", &fantasy.Error{Kind: tc.kind, Message: "bad \"thing\"", Param: "model"})
			body, status, encErr := EncodeError(err)
			if encErr != nil || status != tc.status {
				t.Fatalf("EncodeError = status %d, error %v", status, encErr)
			}
			want := tc.msg
			if want == "" {
				want = `bad "thing"`
			}
			wire := parseError(body)
			if wire.Message != want || wire.Param != "model" || wire.Type != tc.typ || wire.Code != tc.code {
				t.Fatalf("body %s parsed as %+v", body, wire)
			}
		})
	}
}

func TestEncodeErrorPreservesCodeAndPlainError(t *testing.T) {
	body, status, err := EncodeError(&fantasy.Error{Kind: fantasy.ErrInvalidRequest, Code: "custom", Message: "bad"})
	if err != nil || status != 400 {
		t.Fatal(status, err)
	}
	wire := parseError(body)
	if wire.Code != "custom" || wire.Type != "invalid_request_error" {
		t.Fatalf("%+v", wire)
	}
	// A plain error's text stays inside the gateway.
	body, status, err = EncodeError(errors.New("plain"))
	if err != nil || status != 500 {
		t.Fatal(status, err)
	}
	wire = parseError(body)
	if wire.Message != "upstream request failed" || wire.Type != "server_error" {
		t.Fatalf("%+v", wire)
	}
}

func TestEncodeErrorRedactsInternalErrors(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		status int
		msg    string
	}{
		{"dial", errors.New("dial tcp 10.1.2.3:443: connection refused"), 500, "upstream request failed"},
		{"cause", &fantasy.Error{Kind: fantasy.ErrTransient, Cause: errors.New("dial tcp 10.1.2.3:443")}, 500, "upstream request failed"},
		{"provider", &fantasy.Error{Kind: fantasy.ErrUnknown, Message: "upstream provider said no"}, 500, "upstream request failed"},
		{"auth", &fantasy.Error{Kind: fantasy.ErrAuth, Message: "secret AKIAIOSFODNN7EXAMPLE"}, 401, "auth error"},
		{"quota", &fantasy.Error{Kind: fantasy.ErrQuota, Message: "secret org-123"}, 429, "quota error"},
		{"overloaded", &fantasy.Error{Kind: fantasy.ErrOverloaded, Message: "arn:aws:bedrock:123456789012:secret"}, 503, "overloaded error"},
		{"transient", &fantasy.Error{Kind: fantasy.ErrTransient, Message: "<html>secret proxy</html>"}, 500, "upstream request failed"},
		{"deadline", context.DeadlineExceeded, 504, "upstream request timed out"},
		{"wrapped-deadline", fmt.Errorf("read: %w", context.DeadlineExceeded), 504, "upstream request timed out"},
		{"canceled", context.Canceled, 499, "request canceled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, status, err := EncodeError(tc.err)
			if err != nil || status != tc.status {
				t.Fatalf("EncodeError = status %d, error %v", status, err)
			}
			wire := parseError(body)
			if wire.Message != tc.msg {
				t.Fatalf("body %s parsed as %+v, want message %q", body, wire, tc.msg)
			}
			if strings.Contains(string(body), "secret") || strings.Contains(string(body), "AKIA") || strings.Contains(string(body), "arn:aws") {
				t.Fatalf("internal error text reached the client: %s", body)
			}
		})
	}
}
