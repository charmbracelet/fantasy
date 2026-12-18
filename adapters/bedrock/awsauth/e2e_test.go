package awsauth

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/credentials"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/bedrock"
	"charm.land/fantasy/v2/internal/cassette"
	"charm.land/fantasy/v2/transport"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestEndToEndGzip signs through bedrock.NewMessages with gzip on, then re-signs
// the request as received, the way the service verifies it.
func TestEndToEndGzip(t *testing.T) {
	raw, err := os.ReadFile("../testdata/TestBedrockBasicAuth_simple_streaming_0.eventstream")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1700000000, 0)
	creds := aws.Credentials{AccessKeyID: "AKID", SecretAccessKey: "SECRET", SessionToken: "SESSION"}
	a := NewSigV4(credentials.StaticCredentialsProvider{Value: creds}, "us-west-2")
	a.now = func() time.Time { return now }
	c := bedrock.NewMessages(a.Region, a)
	c.Transport.Compress = &transport.Gzip{}
	c.Transport.HTTP = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		wire, _ := io.ReadAll(r.Body)
		if r.Header.Get("Content-Encoding") != "gzip" {
			t.Errorf("not compressed")
		}
		// Rebuild the request from what arrived and sign it again.
		check, _ := http.NewRequest(r.Method, r.URL.String(), bytes.NewReader(wire))
		for k, v := range r.Header {
			if k != "Authorization" && k != "Traceparent" {
				check.Header[k] = v
			}
		}
		check.ContentLength = int64(len(wire))
		sum := sha256.Sum256(wire)
		if err := v4.NewSigner().SignHTTP(t.Context(), creds, check, hex.EncodeToString(sum[:]), "bedrock", "us-west-2", now); err != nil {
			t.Fatal(err)
		}
		if got, want := r.Header.Get("Authorization"), check.Header.Get("Authorization"); got != want || !strings.Contains(got, "content-encoding") {
			t.Errorf("signature mismatch:\n got %s\nwant %s", got, want)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/vnd.amazon.eventstream"}}, Body: io.NopCloser(bytes.NewReader(raw)), Request: r}, nil
	})}
	resp, err := fantasy.Generate(t.Context(), c, &fantasy.Request{
		Model:    "us.anthropic.claude-haiku-4-5-20251001-v1:0",
		System:   []fantasy.Part{fantasy.TextPart(strings.Repeat("You are a helpful assistant. ", 100))},
		Messages: []fantasy.Message{fantasy.User("Say hi in Portuguese")},
		Header:   map[string][]string{"Traceparent": {"00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text() == "" {
		t.Fatal("no text")
	}
}

// TestChatSigV4 checks the OpenAI-compatible endpoint signs with service
// "bedrock" over its own path, with no change to Auth.
func TestChatSigV4(t *testing.T) {
	is, err := cassette.Load("../../../testdata/cassettes/v2/bedrock-chat/TestLiveChatText/qwen.qwen3-32b-v1_0.json")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1700000000, 0)
	creds := aws.Credentials{AccessKeyID: "AKID", SecretAccessKey: "SECRET"}
	a := NewSigV4(credentials.StaticCredentialsProvider{Value: creds}, "us-east-1")
	a.now = func() time.Time { return now }
	c := bedrock.NewChatCompletions(a.Region, a)
	replay := cassette.NewReplayer(is)
	c.Transport.HTTP = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		wire, _ := io.ReadAll(r.Body)
		if r.URL.Path != "/openai/v1/chat/completions" {
			t.Errorf("path %s", r.URL.Path)
		}
		check, _ := http.NewRequest(r.Method, r.URL.String(), bytes.NewReader(wire))
		for k, v := range r.Header {
			if k != "Authorization" {
				check.Header[k] = v
			}
		}
		check.ContentLength = int64(len(wire))
		sum := sha256.Sum256(wire)
		if err := v4.NewSigner().SignHTTP(t.Context(), creds, check, hex.EncodeToString(sum[:]), "bedrock", "us-east-1", now); err != nil {
			t.Fatal(err)
		}
		got := r.Header.Get("Authorization")
		if got != check.Header.Get("Authorization") || !strings.Contains(got, "/us-east-1/bedrock/aws4_request") {
			t.Errorf("signature mismatch:\n got %s\nwant %s", got, check.Header.Get("Authorization"))
		}
		r.Body = io.NopCloser(bytes.NewReader(wire))
		return replay.RoundTrip(r)
	})}
	text, err := fantasy.Text(t.Context(), c, &fantasy.Request{
		Model:     "qwen.qwen3-32b-v1:0",
		MaxTokens: 512,
		Messages:  []fantasy.Message{fantasy.User("Reply with exactly the word: pineapple")},
	})
	if err != nil || text != "pineapple" {
		t.Fatal(text, err)
	}
}
