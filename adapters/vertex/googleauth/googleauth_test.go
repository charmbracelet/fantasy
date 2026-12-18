package googleauth_test

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/adapters/vertex"
	"charm.land/fantasy/v2/adapters/vertex/googleauth"
	"golang.org/x/oauth2"
)

type source struct {
	n   int
	err error
}

func (s *source) Token() (*oauth2.Token, error) {
	s.n++
	if s.err != nil {
		return nil, s.err
	}
	return &oauth2.Token{AccessToken: "ya29.t", Expiry: time.Now().Add(time.Hour)}, nil
}

type rt func(*http.Request) (*http.Response, error)

func (f rt) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAuthorize(t *testing.T) {
	src := &source{}
	c := vertex.NewGenerateContent("p", "global", googleauth.New(src))
	var auth []string
	c.Transport.HTTP = &http.Client{Transport: rt(func(r *http.Request) (*http.Response, error) {
		auth = append(auth, r.Header.Get("Authorization"))
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Request: r,
			Body: io.NopCloser(strings.NewReader("data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"ok\"}]},\"finishReason\":\"STOP\"}]}\n\n"))}, nil
	})}
	for range 2 {
		if _, err := fantasy.Generate(t.Context(), c, &fantasy.Request{Model: "g", Messages: []fantasy.Message{fantasy.User("hi")}}); err != nil {
			t.Fatal(err)
		}
	}
	if len(auth) != 2 || auth[0] != "Bearer ya29.t" || auth[1] != auth[0] || src.n != 1 {
		t.Errorf("auth %v, %d token fetches", auth, src.n)
	}
}

func TestTokenError(t *testing.T) {
	boom := errors.New("refresh failed")
	c := vertex.NewMessages("p", "global", googleauth.New(&source{err: boom}))
	c.Transport.HTTP = &http.Client{Transport: rt(func(*http.Request) (*http.Response, error) { t.Fatal("sent"); return nil, nil })}
	_, err := fantasy.Generate(t.Context(), c, &fantasy.Request{Model: "claude", MaxTokens: 1, Messages: []fantasy.Message{fantasy.User("hi")}})
	if fantasy.KindOf(err) != fantasy.ErrAuth || !errors.Is(err, boom) {
		t.Errorf("%v", err)
	}
}
