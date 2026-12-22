package awsauth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/smithy-go/auth/bearer"
	"github.com/aws/smithy-go/logging"

	"charm.land/fantasy/v2/adapters/bedrock"
)

var suiteTime = time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC)

// TestSuite checks against the published AWS SigV4 test suite vectors
// (aws-sig-v4-test-suite, as vendored by botocore and aws-sdk-ruby).
func TestSuite(t *testing.T) {
	tests := []struct {
		name, contentType, body, want string
	}{
		{"post-vanilla", "", "",
			"AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/service/aws4_request, SignedHeaders=host;x-amz-date, Signature=5da7c1a2acd57cee7505fc6676e4e544621c30862966e37dddb68e92efbe5d6b"},
		{"post-x-www-form-urlencoded", "application/x-www-form-urlencoded", "Param1=value1",
			"AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/service/aws4_request, SignedHeaders=content-type;host;x-amz-date, Signature=ff11897932ad3f4e8b18135d722051e5ac45fc38421b1da7b9d196a0fe09473a"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := NewSigV4(credentials.NewStaticCredentialsProvider("AKIDEXAMPLE", "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY", ""), "us-east-1")
			a.service = "service"
			a.now = func() time.Time { return suiteTime }
			// The suite's requests carry no Content-Length, so the body is
			// only hashed, not attached.
			req, _ := http.NewRequest("POST", "https://example.amazonaws.com/", nil)
			if tt.contentType != "" {
				req.Header.Set("Content-Type", tt.contentType)
			}
			if err := a.Authorize(context.Background(), req, []byte(tt.body)); err != nil {
				t.Fatal(err)
			}
			if got := req.Header.Get("Authorization"); got != tt.want {
				t.Fatalf("got  %s\nwant %s", got, tt.want)
			}
			if req.Header.Get("X-Amz-Date") != "20150830T123600Z" {
				t.Fatal(req.Header)
			}
		})
	}
}

func bedrockRequest(t *testing.T) (*http.Request, []byte) {
	body := []byte(`{"max_tokens":4000,"messages":[{"content":[{"text":"hi","type":"text"}],"role":"user"}],"anthropic_version":"bedrock-2023-05-31"}`)
	req, err := http.NewRequest("POST", bedrock.BaseURL("us-west-2")+streamPath("us.anthropic.claude-haiku-4-5-20251001-v1:0", true), strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "fantasy-test")
	req.Header.Set("Traceparent", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01")
	return req, body
}

func TestBedrockSignature(t *testing.T) {
	sign := func() *http.Request {
		a := NewSigV4(credentials.NewStaticCredentialsProvider("AKID", "SECRET", "SESSION"), "us-west-2")
		a.now = func() time.Time { return time.Unix(1700000000, 0) }
		req, body := bedrockRequest(t)
		if err := a.Authorize(context.Background(), req, body); err != nil {
			t.Fatal(err)
		}
		return req
	}
	r1, r2 := sign(), sign()
	auth := r1.Header.Get("Authorization")
	if auth == "" || auth != r2.Header.Get("Authorization") {
		t.Fatalf("unstable signature:\n%s\n%s", auth, r2.Header.Get("Authorization"))
	}
	for _, want := range []string{
		"AWS4-HMAC-SHA256 Credential=AKID/20231114/us-west-2/bedrock/aws4_request",
		"SignedHeaders=content-length;content-type;host;x-amz-date;x-amz-security-token,",
	} {
		if !strings.Contains(auth, want) {
			t.Errorf("Authorization %q lacks %q", auth, want)
		}
	}
	if r1.Header.Get("X-Amz-Date") != "20231114T221320Z" || r1.Header.Get("X-Amz-Security-Token") != "SESSION" {
		t.Errorf("headers %v", r1.Header)
	}
	if r1.Header.Get("Traceparent") == "" {
		t.Error("traceparent dropped")
	}
	// Model ids with ':' keep their escaping, which SigV4 double-encodes.
	if r1.URL.EscapedPath() != "/model/us.anthropic.claude-haiku-4-5-20251001-v1%3A0/invoke-with-response-stream" {
		t.Error(r1.URL.EscapedPath())
	}
}

func TestBodyIsSigned(t *testing.T) {
	a := NewSigV4(credentials.NewStaticCredentialsProvider("AKID", "SECRET", ""), "us-east-1")
	a.now = func() time.Time { return suiteTime }
	sig := func(body string) string {
		req, _ := http.NewRequest("POST", "https://example.com/", nil)
		_ = a.Authorize(context.Background(), req, []byte(body))
		return req.Header.Get("Authorization")
	}
	if sig("a") == sig("b") {
		t.Fatal("body not part of the signature")
	}
}

// isolate points the AWS config loader at empty files and no IMDS.
func isolate(t *testing.T) {
	dir := t.TempDir()
	for k, v := range map[string]string{
		"AWS_CONFIG_FILE":             filepath.Join(dir, "config"),
		"AWS_SHARED_CREDENTIALS_FILE": filepath.Join(dir, "credentials"),
		"AWS_EC2_METADATA_DISABLED":   "true",
		"AWS_PROFILE":                 "",
		"AWS_ACCESS_KEY_ID":           "",
		"AWS_SECRET_ACCESS_KEY":       "",
		"AWS_SESSION_TOKEN":           "",
		"AWS_REGION":                  "",
		"AWS_DEFAULT_REGION":          "",
		bedrock.EnvAPIKey:             "",
	} {
		t.Setenv(k, v)
	}
}

func TestLoadEnvCredentials(t *testing.T) {
	isolate(t)
	t.Setenv("AWS_ACCESS_KEY_ID", "AKID")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "SECRET")
	t.Setenv("AWS_REGION", "eu-west-1")
	a, err := Default(context.Background(), Config{})
	if err != nil {
		t.Fatal(err)
	}
	if a.Region != "eu-west-1" || a.bearer != "" || a.creds == nil {
		t.Fatalf("%+v", a)
	}
	a, err = Default(context.Background(), Config{Region: "ap-southeast-2"})
	if err != nil || a.Region != "ap-southeast-2" {
		t.Fatal(a, err)
	}
	req, body := bedrockRequest(t)
	if err := a.Authorize(context.Background(), req, body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(req.Header.Get("Authorization"), "/ap-southeast-2/bedrock/aws4_request") {
		t.Fatal(req.Header.Get("Authorization"))
	}
}

func TestLoadSharedProfile(t *testing.T) {
	isolate(t)
	creds := os.Getenv("AWS_SHARED_CREDENTIALS_FILE")
	os.WriteFile(creds, []byte("[work]\naws_access_key_id = PROFILEKEY\naws_secret_access_key = s\n"), 0o600)
	t.Setenv("AWS_PROFILE", "work")
	a, err := Default(context.Background(), Config{})
	if err != nil {
		t.Fatal(err)
	}
	if a.Region != bedrock.DefaultRegion {
		t.Fatal(a.Region)
	}
	req, body := bedrockRequest(t)
	if err := a.Authorize(context.Background(), req, body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(req.Header.Get("Authorization"), "Credential=PROFILEKEY/") {
		t.Fatal(req.Header.Get("Authorization"))
	}
}

func TestBearerEnvWins(t *testing.T) {
	isolate(t)
	t.Setenv(bedrock.EnvAPIKey, "bedrock-key")
	t.Setenv("AWS_ACCESS_KEY_ID", "AKID")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "SECRET")
	a, err := Default(context.Background(), Config{})
	if err != nil {
		t.Fatal(err)
	}
	req, body := bedrockRequest(t)
	if err := a.Authorize(context.Background(), req, body); err != nil {
		t.Fatal(err)
	}
	if req.Header.Get("Authorization") != "Bearer bedrock-key" || req.Header.Get("X-Amz-Date") != "" {
		t.Fatal(req.Header)
	}
}

// TestSSOBearerIgnored ports v1's fix: an SSO profile fills both
// BearerAuthTokenProvider and Credentials, and Bedrock only accepts SigV4.
func TestSSOBearerIgnored(t *testing.T) {
	isolate(t)
	cfg := aws.Config{
		Region:                  "us-east-1",
		Credentials:             credentials.NewStaticCredentialsProvider("SSOKEY", "s", "tok"),
		BearerAuthTokenProvider: bearer.StaticTokenProvider{Token: bearer.Token{Value: "sso-access-token"}},
	}
	a, err := New(cfg, Config{})
	if err != nil {
		t.Fatal(err)
	}
	req, body := bedrockRequest(t)
	if err := a.Authorize(context.Background(), req, body); err != nil {
		t.Fatal(err)
	}
	if got := req.Header.Get("Authorization"); !strings.HasPrefix(got, "AWS4-HMAC-SHA256 Credential=SSOKEY/") {
		t.Fatal(got)
	}
}

func TestNoCredentials(t *testing.T) {
	isolate(t)
	if _, err := New(aws.Config{}, Config{}); err == nil {
		t.Fatal("want error")
	}
}

func TestCredentialErrorSurfaces(t *testing.T) {
	failing := aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		return aws.Credentials{}, context.DeadlineExceeded
	})
	a := NewSigV4(failing, "us-east-1")
	req, body := bedrockRequest(t)
	if err := a.Authorize(context.Background(), req, body); err == nil {
		t.Fatal("want error")
	}
}

// TestSignRequestVector reproduces aws-sdk-go-v2's TestSignRequest
// (aws/signer/v4/v4_test.go), whose signature is fixed in that repo.
func TestSignRequestVector(t *testing.T) {
	a := NewSigV4(credentials.NewStaticCredentialsProvider("AKID", "SECRET", "SESSION"), "us-east-1")
	a.service = "dynamodb"
	a.now = func() time.Time { return time.Unix(0, 0) }
	req, _ := http.NewRequest("POST", "https://dynamodb.us-east-1.amazonaws.com", strings.NewReader("{}"))
	req.URL.Opaque = "//example.org/bucket/key-._~,!@#$%^&*()"
	req.ContentLength = 2
	req.Header.Set("X-Amz-Target", "prefix.Operation")
	req.Header.Set("Content-Type", "application/x-amz-json-1.0")
	req.Header.Set("X-Amz-Meta-Other-Header", "some-value=!@#$%^&* (+)")
	req.Header.Add("X-Amz-Meta-Other-Header_With_Underscore", "some-value=!@#$%^&* (+)")
	req.Header.Add("X-amz-Meta-Other-Header_With_Underscore", "some-value=!@#$%^&* (+)")
	req.Header.Set("User-Agent", "foo")
	req.Header.Set("X-Amzn-Trace-Id", "bar")
	req.Header.Set("Expect", "baz")
	req.Header.Set("Transfer-Encoding", "qux")
	req.Header.Set("Traceparent", "00-x-y-01")
	if err := a.Authorize(context.Background(), req, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	want := "AWS4-HMAC-SHA256 Credential=" + "AKID/19700101/us-east-1/dynamodb/aws4_request" +
		", SignedHeaders=content-length;content-type;host;x-amz-date;x-amz-meta-other-header;x-amz-meta-other-header_with_underscore;x-amz-security-token;x-amz-target" +
		", Signature=a518299330494908a70222cec6899f6f32f297f8595f6df1776d998936652ad9"
	if got := req.Header.Get("Authorization"); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	if req.Header.Get("Traceparent") != "00-x-y-01" {
		t.Fatal("traceparent not restored")
	}
}

// TestCanonicalPath checks the signer double-escapes the model segment,
// which Bedrock requires: %3A on the wire, %253A in the canonical request.
func TestCanonicalPath(t *testing.T) {
	for id, want := range map[string]string{
		"us.anthropic.claude-haiku-4-5-20251001-v1:0":        "/model/us.anthropic.claude-haiku-4-5-20251001-v1%253A0/invoke-with-response-stream",
		"arn:aws:bedrock:us-east-1:1:inference-profile/us.x": "/model/arn%253Aaws%253Abedrock%253Aus-east-1%253A1%253Ainference-profile%252Fus.x/invoke-with-response-stream",
	} {
		var canon string
		a := NewSigV4(credentials.NewStaticCredentialsProvider("AKID", "SECRET", ""), "us-east-1")
		a.signer = v4.NewSigner(func(o *v4.SignerOptions) {
			o.LogSigning = true
			o.Logger = logging.LoggerFunc(func(_ logging.Classification, format string, v ...any) {
				canon = fmt.Sprint(v[0])
			})
		})
		req, _ := http.NewRequest("POST", bedrock.BaseURL("")+streamPath(id, true), nil)
		req.Header.Set("Traceparent", "00-x-y-01")
		if err := a.Authorize(context.Background(), req, nil); err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(canon, "\n")
		if len(lines) < 2 || lines[1] != want {
			t.Fatalf("canonical request:\n%s", canon)
		}
		if strings.Contains(canon, "traceparent") {
			t.Fatal("traceparent signed")
		}
	}
}

func TestLoadPrecedence(t *testing.T) {
	isolate(t)
	t.Setenv("AWS_ACCESS_KEY_ID", "AKID")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "SECRET")
	check := func(apiKey, want string) {
		t.Helper()
		a, err := Default(context.Background(), Config{APIKey: apiKey})
		if err != nil {
			t.Fatal(err)
		}
		req, body := bedrockRequest(t)
		if err := a.Authorize(context.Background(), req, body); err != nil {
			t.Fatal(err)
		}
		if got := req.Header.Get("Authorization"); !strings.HasPrefix(got, want) {
			t.Fatalf("apiKey %q: got %s", apiKey, got)
		}
	}
	check("", "AWS4-HMAC-SHA256 Credential=AKID/")
	check("opt-key", "Bearer opt-key")
	t.Setenv(bedrock.EnvAPIKey, "env-key")
	check("opt-key", "Bearer env-key")
}

// streamPath is the InvokeModel streaming path for id, escaped as the AWS
// SDKs escape a path label: every byte but RFC 3986 unreserved ones.
func streamPath(id string, _ bool) string {
	var b strings.Builder
	for i := 0; i < len(id); i++ {
		c := id[i]
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("-._~", c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return "/model/" + b.String() + "/invoke-with-response-stream"
}

// TestSigningRegionFeedsBedrock: Auth exposes the region it signs for, so
// the bedrock constructors build that region's host when their region
// argument is empty; before, they built a us-east-1 host under a signature
// over another region.
func TestSigningRegionFeedsBedrock(t *testing.T) {
	isolate(t)
	t.Setenv("AWS_REGION", "us-east-1")
	a, err := Default(context.Background(), Config{Region: "eu-west-1", APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	if a.SigningRegion() != "eu-west-1" || a.SigningRegion() != a.Region {
		t.Fatalf("signing region %q", a.SigningRegion())
	}
	if got := bedrock.NewMessages("", a).Transport.BaseURL; got != bedrock.BaseURL("eu-west-1") {
		t.Errorf("NewMessages(\"\"): %s", got)
	}
	if got := bedrock.NewConverse("", a).Transport.BaseURL; got != bedrock.BaseURL("eu-west-1") {
		t.Errorf("NewConverse(\"\"): %s", got)
	}
}

// TestNilAuthSigningRegion: a typed-nil *Auth is still an Authorizer that
// satisfies the constructors' regionAuthorizer interface, so asking it for
// its region must not panic; it reports none and the host falls back to
// the environment.
func TestNilAuthSigningRegion(t *testing.T) {
	isolate(t)
	t.Setenv("AWS_REGION", "ap-northeast-1")
	var a *Auth
	if got := a.SigningRegion(); got != "" {
		t.Errorf("nil SigningRegion = %q, want \"\"", got)
	}
	for _, tc := range []struct {
		name   string
		url    func() string
		suffix string
	}{
		{"messages", func() string { return bedrock.NewMessages("", a).Transport.BaseURL }, ""},
		{"converse", func() string { return bedrock.NewConverse("", a).Transport.BaseURL }, ""},
		{"chat", func() string { return bedrock.NewChatCompletions("", a).Transport.BaseURL }, "/openai/v1"},
		{"responses", func() string { return bedrock.NewResponses("", a).Transport.BaseURL }, "/openai/v1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, want := tc.url(), bedrock.BaseURL("ap-northeast-1")+tc.suffix; got != want {
				t.Errorf("got %s, want %s", got, want)
			}
		})
	}
}

// TestLazyDefersLoader checks that Lazy builds an Auth without loading
// config, and that the first Authorize resolves exactly once.
func TestLazyDefersLoader(t *testing.T) {
	var loads atomic.Int32
	a := Lazy(Config{Region: "eu-west-1"})
	a.lazy.load = func(context.Context, Config, ...func(*config.LoadOptions) error) (*Auth, error) {
		loads.Add(1)
		return NewSigV4(credentials.NewStaticCredentialsProvider("AKID", "SECRET", ""), "eu-west-1"), nil
	}
	if loads.Load() != 0 {
		t.Fatal("Lazy loaded credentials before Authorize")
	}
	if got := a.SigningRegion(); got != "eu-west-1" {
		t.Fatalf("SigningRegion before Authorize = %q", got)
	}
	for i := range 2 {
		req, body := bedrockRequest(t)
		if err := a.Authorize(context.Background(), req, body); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(req.Header.Get("Authorization"), "/eu-west-1/bedrock/aws4_request") {
			t.Fatalf("request %d: %s", i, req.Header.Get("Authorization"))
		}
	}
	if loads.Load() != 1 {
		t.Fatalf("loads = %d, want 1", loads.Load())
	}
}

// TestLazyDefersLoadOptions checks that optFns are not applied until the
// first Authorize, i.e. config.LoadDefaultConfig is not called by Lazy.
func TestLazyDefersLoadOptions(t *testing.T) {
	isolate(t)
	t.Setenv("AWS_ACCESS_KEY_ID", "AKID")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "SECRET")
	t.Setenv("AWS_REGION", "us-east-1")
	var calls atomic.Int32
	a := Lazy(Config{}, func(*config.LoadOptions) error { calls.Add(1); return nil })
	if calls.Load() != 0 {
		t.Fatal("Lazy applied load options before Authorize")
	}
	req, body := bedrockRequest(t)
	if err := a.Authorize(context.Background(), req, body); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("load option calls = %d, want 1", calls.Load())
	}
}

// TestLazyConcurrentAuthorize checks that concurrent first requests resolve
// once and sign cleanly (run with -race).
func TestLazyConcurrentAuthorize(t *testing.T) {
	var loads atomic.Int32
	a := Lazy(Config{Region: "us-east-1"})
	a.lazy.load = func(context.Context, Config, ...func(*config.LoadOptions) error) (*Auth, error) {
		loads.Add(1)
		time.Sleep(10 * time.Millisecond) // widen the resolution window
		return NewSigV4(credentials.NewStaticCredentialsProvider("AKID", "SECRET", ""), "us-east-1"), nil
	}
	errs := make(chan error, 64)
	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, err := http.NewRequest("POST", "https://bedrock.us-east-1.amazonaws.com/model/x/invoke", nil)
			if err != nil {
				errs <- err
				return
			}
			if err := a.Authorize(context.Background(), req, []byte("{}")); err != nil {
				errs <- err
				return
			}
			if req.Header.Get("Authorization") == "" {
				errs <- errors.New("no signature")
			}
			if got := a.SigningRegion(); got != "us-east-1" {
				errs <- fmt.Errorf("SigningRegion = %q", got)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if loads.Load() != 1 {
		t.Fatalf("loads = %d, want 1", loads.Load())
	}
}

// TestLazyRetriesAfterFailure checks that a failed resolution is not cached:
// the next Authorize retries and succeeds once credentials appear.
func TestLazyRetriesAfterFailure(t *testing.T) {
	var loads atomic.Int32
	var haveCreds atomic.Bool
	a := Lazy(Config{Region: "us-east-1"})
	a.lazy.load = func(context.Context, Config, ...func(*config.LoadOptions) error) (*Auth, error) {
		loads.Add(1)
		if !haveCreds.Load() {
			return nil, errors.New("no credentials yet")
		}
		return NewSigV4(credentials.NewStaticCredentialsProvider("AKID", "SECRET", ""), "us-east-1"), nil
	}
	req, body := bedrockRequest(t)
	if err := a.Authorize(context.Background(), req, body); err == nil {
		t.Fatal("first Authorize succeeded without credentials")
	}
	if loads.Load() != 1 {
		t.Fatalf("loads after failure = %d, want 1", loads.Load())
	}
	haveCreds.Store(true)
	req, body = bedrockRequest(t)
	if err := a.Authorize(context.Background(), req, body); err != nil {
		t.Fatalf("retry after credentials appeared: %v", err)
	}
	if loads.Load() != 2 {
		t.Fatalf("loads after retry = %d, want 2", loads.Load())
	}
	req, body = bedrockRequest(t)
	if err := a.Authorize(context.Background(), req, body); err != nil {
		t.Fatal(err)
	}
	if loads.Load() != 2 {
		t.Fatalf("loads after success = %d, want 2 (cached)", loads.Load())
	}
}

// TestLazyRetriesWithDefaultLoader exercises the real Default loader: no
// credentials fail the first request, then environment credentials let the
// second request succeed.
func TestLazyRetriesWithDefaultLoader(t *testing.T) {
	isolate(t)
	a := Lazy(Config{})
	req, body := bedrockRequest(t)
	if err := a.Authorize(context.Background(), req, body); err == nil {
		t.Fatal("first Authorize succeeded without credentials")
	}
	t.Setenv("AWS_ACCESS_KEY_ID", "AKID")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "SECRET")
	t.Setenv("AWS_REGION", "us-east-1")
	req, body = bedrockRequest(t)
	if err := a.Authorize(context.Background(), req, body); err != nil {
		t.Fatalf("retry after credentials appeared: %v", err)
	}
	if !strings.Contains(req.Header.Get("Authorization"), "Credential=AKID/") {
		t.Fatal(req.Header.Get("Authorization"))
	}
}

// TestLazySigningRegionBeforeAuthorize checks the region is known before
// any credentials resolve, so bedrock constructors can build the host.
func TestLazySigningRegionBeforeAuthorize(t *testing.T) {
	isolate(t)
	t.Setenv("AWS_REGION", "ap-northeast-1")
	a := Lazy(Config{})
	if got := a.SigningRegion(); got != "ap-northeast-1" {
		t.Fatalf("SigningRegion = %q", got)
	}
	if got := bedrock.NewMessages("", a).Transport.BaseURL; got != bedrock.BaseURL("ap-northeast-1") {
		t.Fatalf("NewMessages base URL = %s", got)
	}
	a = Lazy(Config{Region: "eu-west-1"})
	if got := a.SigningRegion(); got != "eu-west-1" {
		t.Fatalf("explicit SigningRegion = %q", got)
	}
}

// TestLazyPinsRegionOverProfile checks that a Lazy Auth pins its region at
// construction from Config.Region, the environment or us-east-1 and passes
// that region to the deferred loader too, so a shared config profile's
// region never signs for another region than the host the bedrock
// constructors built from SigningRegion. Before, Lazy stored the empty
// Config.Region, Default read the profile's region (us-west-2 here), and
// the request went to the us-east-1 host signed for us-west-2.
func TestLazyPinsRegionOverProfile(t *testing.T) {
	for _, tc := range []struct {
		name       string
		config     Config
		envRegion  string
		wantRegion string
	}{
		{"default", Config{}, "", "us-east-1"},
		{"env", Config{}, "ap-northeast-1", "ap-northeast-1"},
		{"config", Config{Region: "eu-west-1"}, "ap-northeast-1", "eu-west-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolate(t)
			// The shared profile names us-west-2, which none of the cases want.
			if err := os.WriteFile(os.Getenv("AWS_CONFIG_FILE"), []byte("[default]\nregion = us-west-2\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(os.Getenv("AWS_SHARED_CREDENTIALS_FILE"),
				[]byte("[default]\naws_access_key_id = PROFILEKEY\naws_secret_access_key = s\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("AWS_REGION", tc.envRegion)
			a := Lazy(tc.config)
			if got := a.SigningRegion(); got != tc.wantRegion {
				t.Fatalf("SigningRegion before Authorize = %q, want %q", got, tc.wantRegion)
			}
			base := bedrock.NewMessages("", a).Transport.BaseURL
			if want := bedrock.BaseURL(tc.wantRegion); base != want {
				t.Fatalf("base URL = %s, want %s", base, want)
			}
			req, err := http.NewRequest("POST", base+streamPath("us.anthropic.claude-haiku-4-5-20251001-v1:0", true), strings.NewReader("{}"))
			if err != nil {
				t.Fatal(err)
			}
			if err := a.Authorize(context.Background(), req, []byte("{}")); err != nil {
				t.Fatal(err)
			}
			if auth := req.Header.Get("Authorization"); !strings.Contains(auth, "/"+tc.wantRegion+"/bedrock/aws4_request") {
				t.Fatalf("Authorization %q does not sign for %s", auth, tc.wantRegion)
			}
			if got := a.SigningRegion(); got != tc.wantRegion {
				t.Fatalf("SigningRegion after Authorize = %q, want %q", got, tc.wantRegion)
			}
		})
	}
}

// TestLazyBearerShortCircuits checks a key already present skips the lazy
// loader entirely, matching Default.
func TestLazyBearerShortCircuits(t *testing.T) {
	isolate(t)
	t.Setenv(bedrock.EnvAPIKey, "bedrock-key")
	a := Lazy(Config{Region: "us-west-2"})
	if a.lazy != nil || a.bearer != "bedrock-key" {
		t.Fatalf("%+v", a)
	}
	req, body := bedrockRequest(t)
	if err := a.Authorize(context.Background(), req, body); err != nil {
		t.Fatal(err)
	}
	if req.Header.Get("Authorization") != "Bearer bedrock-key" {
		t.Fatal(req.Header.Get("Authorization"))
	}
}
