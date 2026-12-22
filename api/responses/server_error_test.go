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
		{fantasy.ErrRateLimit, 429, "rate_limit_exceeded", "rate_limit_exceeded", "rate limit error"},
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
			status, _, body := EncodeError(err)
			if status != tc.status {
				t.Fatalf("EncodeError = status %d", status)
			}
			want, param := tc.msg, "" // a redacted kind loses its param too
			if want == "" {
				want, param = `bad "thing"`, "model"
			}
			wire := parseError(body)
			if wire.Message != want || wire.Param != param || wire.Type != tc.typ || wire.Code != tc.code {
				t.Fatalf("body %s parsed as %+v", body, wire)
			}
		})
	}
}

func TestEncodeErrorCodeAndPlainError(t *testing.T) {
	// A code the client reads the kind from is kept; any other gives way to
	// the API's own for the kind.
	_, _, body := EncodeError(&fantasy.Error{Kind: fantasy.ErrContextOverflow, Code: "string_above_max_length", Message: "bad"})
	if wire := parseError(body); wire.Code != "string_above_max_length" {
		t.Fatalf("%+v", wire)
	}
	status, _, body := EncodeError(&fantasy.Error{Kind: fantasy.ErrInvalidRequest, Code: "custom", Message: "bad"})
	if status != 400 {
		t.Fatal(status)
	}
	wire := parseError(body)
	if wire.Code != "invalid_request_error" || wire.Type != "invalid_request_error" {
		t.Fatalf("%+v", wire)
	}
	// This API's own unlisted code of an invalid request is kept; another
	// API's, or a code that names another kind, is not.
	for _, tc := range []struct{ api, code, want string }{
		{API, "unsupported_parameter", "unsupported_parameter"},
		{API, "rate_limit_exceeded", "invalid_request_error"},
		{API, "", "invalid_request_error"},
		{"converse", "ValidationException", "invalid_request_error"},
		{"", "unsupported_parameter", "invalid_request_error"},
	} {
		_, _, body = EncodeError(&fantasy.Error{Kind: fantasy.ErrInvalidRequest, API: tc.api, Code: tc.code, Message: "bad"})
		if wire = parseError(body); wire.Code != tc.want {
			t.Errorf("api %q code %q gave %q, want %q", tc.api, tc.code, wire.Code, tc.want)
		}
	}
	// A plain error's text stays inside the gateway.
	status, _, body = EncodeError(errors.New("plain"))
	if status != 500 {
		t.Fatal(status)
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
			status, _, body := EncodeError(tc.err)
			if status != tc.status {
				t.Fatalf("EncodeError = status %d", status)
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
