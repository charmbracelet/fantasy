package bedrock

import (
	"context"
	"net/http"
	"testing"

	"charm.land/fantasy/v2/transport"
)

// signedAuth knows the region it signs for, as awsauth.Auth does.
type signedAuth struct{ region string }

func (signedAuth) Authorize(context.Context, *http.Request, []byte) error { return nil }
func (a signedAuth) SigningRegion() string                                { return a.region }

// TestRegionFromAuthorizer: an empty region argument takes the Authorizer's
// signing region before the environment, so the host and the signature
// agree; before, it built a us-east-1 host for a signature over another
// region, which Bedrock rejects.
func TestRegionFromAuthorizer(t *testing.T) {
	t.Setenv("AWS_REGION", "ap-northeast-1")
	t.Setenv("AWS_DEFAULT_REGION", "")
	auth := signedAuth{region: "eu-west-1"}
	for _, tc := range []struct {
		name   string
		url    func(region string, auth transport.Authorizer) string
		suffix string
	}{
		{"messages", func(r string, a transport.Authorizer) string { return NewMessages(r, a).Transport.BaseURL }, ""},
		{"converse", func(r string, a transport.Authorizer) string { return NewConverse(r, a).Transport.BaseURL }, ""},
		{"chat", func(r string, a transport.Authorizer) string { return NewChatCompletions(r, a).Transport.BaseURL }, "/openai/v1"},
		{"responses", func(r string, a transport.Authorizer) string { return NewResponses(r, a).Transport.BaseURL }, "/openai/v1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.url("", auth); got != BaseURL("eu-west-1")+tc.suffix {
				t.Errorf("signing region: got %s, want %s", got, BaseURL("eu-west-1")+tc.suffix)
			}
			if got := tc.url("us-west-2", auth); got != BaseURL("us-west-2")+tc.suffix {
				t.Errorf("explicit region: got %s", got)
			}
			if got := tc.url("", signedAuth{}); got != BaseURL("ap-northeast-1")+tc.suffix {
				t.Errorf("empty signing region: got %s", got)
			}
			if got := tc.url("", transport.Bearer("k")); got != BaseURL("ap-northeast-1")+tc.suffix {
				t.Errorf("plain authorizer: got %s", got)
			}
		})
	}
}
