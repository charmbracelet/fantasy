// Package awsauth authorizes Bedrock requests with credentials from the
// AWS SDK's default chain. It is an optional package: only programs that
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
	"slices"
	"sync/atomic"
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
	// For a Lazy Auth it is pinned when the Auth is built, from Config.Region,
	// then AWS_REGION/AWS_DEFAULT_REGION, then us-east-1: a region in a shared
	// config profile never overrides it, so the host the bedrock constructors
	// build from SigningRegion and the region SigV4 signs for always agree.
	Region string

	bearer  string
	creds   aws.CredentialsProvider
	signer  *v4.Signer
	service string
	now     func() time.Time

	lazy     *lazyAuth
	resolved atomic.Pointer[Auth]
}

// lazyAuth holds the inputs Lazy defers until the first request and the
// lock that serializes resolution.
type lazyAuth struct {
	lock   chan struct{} // capacity 1, so a waiter can give up with its ctx
	o      Config
	optFns []func(*config.LoadOptions) error
	load   func(context.Context, Config, ...func(*config.LoadOptions) error) (*Auth, error)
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
	if a.lazy != nil {
		if r := a.resolved.Load(); r != nil {
			return r.Region
		}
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

// Lazy returns an Auth that resolves credentials through Default on its
// first Authorize call instead of now. Building provider clients therefore
// does not block on the credential chain (IMDS, SSO, shared files) and does
// not fail before a request is made; a request reports the credential error
// only when it is sent.
//
// Region is pinned at construction to o.Region, then AWS_REGION and
// AWS_DEFAULT_REGION, then us-east-1, and that value is what the deferred
// load receives as Config.Region. SigningRegion therefore works before the
// first request, and neither it nor the SigV4 signing region can be
// overridden by a region in ~/.aws/config or a shared credentials profile:
// the host the bedrock constructors build and the region signed for always
// agree. A bearer key (AWS_BEARER_TOKEN_BEDROCK or o.APIKey) still
// short-circuits at construction because reading it costs nothing.
//
// Resolution happens once, one request at a time; a request waiting for
// another's load gives up when its ctx ends. A failure is not cached, so a
// later request retries (for example after `aws sso login`).
func Lazy(o Config, optFns ...func(*config.LoadOptions) error) *Auth {
	region := cmp.Or(o.Region, bedrock.Region(), bedrock.DefaultRegion)
	if a := bearerAuth(region, o); a != nil {
		return a
	}
	// Pin the region the Auth reports: with o.Region left empty the deferred
	// Default would read a shared config profile's region and sign for it
	// against the host the bedrock constructors built for region.
	o.Region = region
	return &Auth{
		Region: region,
		lazy: &lazyAuth{
			lock:   make(chan struct{}, 1),
			o:      o,
			optFns: slices.Clone(optFns),
			load:   Default,
		},
	}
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
	if a.lazy != nil {
		r := a.resolved.Load()
		if r == nil {
			var err error
			r, err = a.resolve(ctx)
			if err != nil {
				return err
			}
		}
		err := r.authorize(ctx, req, body)
		if err != nil {
			// A cached provider can fail before credentials appear (IMDS,
			// expired SSO); drop it so the next request reloads the chain.
			a.resolved.CompareAndSwap(r, nil)
		}
		return err
	}
	return a.authorize(ctx, req, body)
}

// resolve loads credentials once and caches them; a failed load leaves the
// Auth unresolved so the next Authorize retries.
func (a *Auth) resolve(ctx context.Context) (*Auth, error) {
	l := a.lazy
	select {
	case l.lock <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-l.lock }()
	if r := a.resolved.Load(); r != nil {
		return r, nil
	}
	load := l.load
	if load == nil {
		load = Default
	}
	r, err := load(ctx, l.o, l.optFns...)
	if err != nil {
		return nil, err
	}
	a.resolved.Store(r)
	return r, nil
}

func (a *Auth) authorize(ctx context.Context, req *http.Request, body []byte) error {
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
