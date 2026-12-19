package generatecontent

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/sse"
	"charm.land/fantasy/v2/transport"
)

type funcRT func(*http.Request) (*http.Response, error)

func (f funcRT) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func reply(status int, ctype, body string) funcRT {
	return func(r *http.Request) (*http.Response, error) {
		io.Copy(io.Discard, r.Body)
		r.Body.Close()
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {ctype}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	}
}

func testRequest() *fantasy.Request {
	return &fantasy.Request{Model: "m", MaxTokens: 1, Messages: []fantasy.Message{fantasy.User("hi")}}
}

// TestAdapterErrorWrapped: Adapter.Error returning a *fantasy.Error inside
// another error keeps that classification; before, it was silently
// replaced by the default one. A nil result, a typed nil wrapped or not,
// and a non-fantasy error still fall back to the default classification. A
// typed nil first in a joined chain does not hide a real *fantasy.Error
// behind it: before, errors.AsType returned the nil pointer, the default
// classification won, and a caller reading the result through errors.AsType
// dereferenced nil.
func TestAdapterErrorWrapped(t *testing.T) {
	quota := &fantasy.Error{Kind: fantasy.ErrQuota, API: API, Message: "out of credit"}
	for _, tc := range []struct {
		name string
		ret  error
		want fantasy.ErrorKind
	}{
		{"wrapped", fmt.Errorf("adapter: %w", quota), fantasy.ErrQuota},
		{"double wrapped", errors.Join(errors.New("outer"), fmt.Errorf("inner: %w", quota)), fantasy.ErrQuota},
		{"wrapped typed nil", fmt.Errorf("adapter: %w", (*fantasy.Error)(nil)), fantasy.ErrTransient},
		{"typed nil", (*fantasy.Error)(nil), fantasy.ErrTransient},
		{"typed nil before real", errors.Join((*fantasy.Error)(nil), quota), fantasy.ErrQuota},
		{"typed nil before wrapped", errors.Join((*fantasy.Error)(nil), fmt.Errorf("inner: %w", quota)), fantasy.ErrQuota},
		{"typed nil before other", errors.Join((*fantasy.Error)(nil), errors.New("boom")), fantasy.ErrTransient},
		{"nil", nil, fantasy.ErrTransient},
		{"other", errors.New("boom"), fantasy.ErrTransient},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &Client{Transport: transport.Client{BaseURL: "http://x", HTTP: &http.Client{Transport: reply(500, "application/json", `{}`)}}}
			c.Adapter.Error = func(*transport.StatusError) error { return tc.ret }
			_, err := fantasy.Generate(t.Context(), c, testRequest())
			if fantasy.KindOf(err) != tc.want {
				t.Fatalf("got %v, want kind %v", err, tc.want)
			}
			if tc.want == fantasy.ErrQuota {
				if !errors.Is(err, fantasy.ErrQuota) {
					t.Errorf("errors.Is(err, ErrQuota) is false: %v", err)
				}
				// A caller reading the error through errors.AsType must
				// not get the typed nil back.
				if fe, ok := errors.AsType[*fantasy.Error](err); !ok || fe == nil {
					t.Errorf("errors.AsType gives %v, %v: the typed nil still hides the real error (%v)", fe, ok, err)
				}
			}
			if tc.name == "other" && !errors.Is(err, tc.ret) {
				t.Errorf("plain error lost as Cause: %v", err)
			}
		})
	}
}

// TestAdapterEventsNil: an Adapter.Events that returns nil fails the
// request with an ErrUnknown error instead of panicking.
func TestAdapterEventsNil(t *testing.T) {
	c := &Client{
		Transport: transport.Client{BaseURL: "http://x", HTTP: &http.Client{Transport: reply(200, "text/event-stream", "data: {}\n\n")}},
		Adapter:   Adapter{Events: func(*http.Response) sse.Source { return nil }},
	}
	_, err := fantasy.Generate(t.Context(), c, testRequest())
	fe, ok := errors.AsType[*fantasy.Error](err)
	if !ok || fe.Kind != fantasy.ErrUnknown || fe.API != API || fe.Message != "adapter returned no event source" {
		t.Fatalf("got %#v", err)
	}
}

// TestNewEmptyKey: an empty key installs no authorizer, as
// chatcompletions.New does, so no empty "x-goog-api-key" header goes out; before,
// generatecontent.New("") sent one.
func TestNewEmptyKey(t *testing.T) {
	if c := New(""); c.Transport.Auth != nil {
		t.Fatalf("New(\"\") installed %T", c.Transport.Auth)
	}
	var seen http.Header
	c := New("")
	c.Transport.HTTP = &http.Client{Transport: funcRT(func(r *http.Request) (*http.Response, error) {
		seen = r.Header.Clone()
		return reply(200, "application/json", "`{}`")(r)
	})}
	for range c.Stream(t.Context(), testRequest()) {
	}
	if seen == nil {
		t.Fatal("no request was sent")
	}
	if seen.Get("x-goog-api-key") != "" {
		t.Errorf("empty key sent x-goog-api-key: %v", seen.Get("x-goog-api-key"))
	}
	if c := New("k"); c.Transport.Auth == nil {
		t.Fatal("New(\"k\") installed no authorizer")
	}
}
