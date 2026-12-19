// Package awsauth authorizes Bedrock requests with credentials from the
// AWS SDK's default chain. It is its own module so only programs that
// import it pay for aws-sdk-go-v2.
package awsauth

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"time"

	"charm.land/fantasy/v2/adapters/bedrock"
	"charm.land/fantasy/v2/transport"
	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/config"
)

// Config selects the region and an optional Bedrock API key.
type Config struct {
	// Region overrides AWS_REGION and the shared config's region.
	Region string
	// APIKey is a Bedrock API key; AWS_BEARER_TOKEN_BEDROCK takes precedence.
	APIKey string
}

// Auth authorizes with a Bedrock API key as a bearer token, or with SigV4.
type Auth struct {
	// Region is the signing region; pass it to the bedrock constructors.
	Region string

	bearer  string
	creds   aws.CredentialsProvider
	signer  *v4.Signer
	service string
	now     func() time.Time
}

var _ transport.Authorizer = (*Auth)(nil)

// SigningRegion returns the region a signs for, or "" for a nil a: a
// typed-nil *Auth still satisfies the constructors' regionAuthorizer
// interface, so they must be able to ask it without a panic. The bedrock
// constructors read it when their region argument is empty, so the host
// they build is the region the signature covers. It is a method because
// the signing region is the exported Region field.
func (a *Auth) SigningRegion() string {
	if a == nil {
		return ""
	}
	return a.Region
}

// Default resolves credentials in v1's order: AWS_BEARER_TOKEN_BEDROCK,
// then o.APIKey, then SigV4 with the default AWS chain (env, shared files,
// profiles, SSO, assume-role, credential_process, IMDS). optFns tune how
// the AWS config is loaded, as for config.LoadDefaultConfig.
//
// A key short-circuits before any config is loaded: it needs no credential
// chain, and loading one can wait on IMDS for seconds. So a key's region is
// o.Region, then the environment, then us-east-1, while New also has
// cfg.Region, which the default chain fills from those same variables.
func Default(ctx context.Context, o Config, optFns ...func(*config.LoadOptions) error) (*Auth, error) {
	if a := bearerAuth(cmp.Or(o.Region, bedrock.Region()), o); a != nil {
		return a, nil
	}
	cfg, err := config.LoadDefaultConfig(ctx, optFns...)
	if err != nil {
		return nil, err
	}
	return New(cfg, o)
}

// New builds an Auth from an existing aws.Config, with the same
// precedence as Default. cfg.BearerAuthTokenProvider is ignored: for SSO
// profiles it holds the SSO token, which Bedrock rejects ("Invalid API
// Key format"), so SigV4 must win.
func New(cfg aws.Config, o Config) (*Auth, error) {
	region := cmp.Or(o.Region, cfg.Region, bedrock.DefaultRegion)
	if a := bearerAuth(region, o); a != nil {
		return a, nil
	}
	if cfg.Credentials == nil {
		return nil, errors.New("awsauth: no AWS credentials found")
	}
	return NewSigV4(cfg.Credentials, region), nil
}

// bearerAuth is a key-authorized Auth for region (empty means us-east-1), or
// nil when neither AWS_BEARER_TOKEN_BEDROCK nor o.APIKey is set.
func bearerAuth(region string, o Config) *Auth {
	key := cmp.Or(os.Getenv(bedrock.EnvAPIKey), o.APIKey)
	if key == "" {
		return nil
	}
	return &Auth{Region: cmp.Or(region, bedrock.DefaultRegion), bearer: key}
}

// NewSigV4 signs with creds, cached until they near expiry.
func NewSigV4(creds aws.CredentialsProvider, region string) *Auth {
	if _, ok := creds.(*aws.CredentialsCache); !ok {
		creds = aws.NewCredentialsCache(creds)
	}
	return &Auth{Region: region, creds: creds, signer: v4.NewSigner(), service: "bedrock", now: time.Now}
}

// Authorize implements transport.Authorizer.
func (a *Auth) Authorize(ctx context.Context, req *http.Request, body []byte) error {
	if a.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+a.bearer)
		return nil
	}
	creds, err := a.creds.Retrieve(ctx)
	if err != nil {
		return err
	}
	// Tracing headers may be rewritten by proxies, so they stay unsigned.
	var held http.Header
	for _, k := range [...]string{"Traceparent", "Tracestate", "Baggage"} {
		if v, ok := req.Header[k]; ok {
			if held == nil {
				held = http.Header{}
			}
			held[k] = v
			delete(req.Header, k)
		}
	}
	sum := sha256.Sum256(body)
	err = a.signer.SignHTTP(ctx, creds, req, hex.EncodeToString(sum[:]), a.service, a.Region, a.now())
	for k, v := range held {
		req.Header[k] = v
	}
	return err
}
