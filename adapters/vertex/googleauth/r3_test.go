package googleauth

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

type blockingSource struct{ release chan struct{} }

func (s blockingSource) Token() (*oauth2.Token, error) {
	<-s.release
	return &oauth2.Token{AccessToken: "tok", Expiry: time.Now().Add(time.Hour)}, nil
}

// A stalled token or metadata server ignored the request's context.
func TestStalledFetchHonorsContext(t *testing.T) {
	release := make(chan struct{})
	eager := New(blockingSource{release})
	lazy := Lazy(context.Background())
	lazy.lazy.find = func(context.Context, ...string) (*google.Credentials, error) {
		<-release
		return lazyCreds("proj", "tok"), nil
	}
	within := func(name string, f func(context.Context) error) {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(10*time.Millisecond, cancel)
		done := make(chan error, 1)
		go func() { done <- f(ctx) }()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("%s: %v", name, err)
			}
		case <-time.After(5 * time.Second): // only bounds a hang
			t.Fatalf("%s: blocked after cancel", name)
		}
	}
	token := func(a *Auth) func(context.Context) error {
		return func(ctx context.Context) error { _, err := a.Token(ctx); return err }
	}
	within("eager Token", token(eager))
	within("eager Token again", token(eager))
	within("lazy Token", token(lazy))
	within("lazy Project", func(ctx context.Context) error { _, err := lazy.Project(ctx); return err })

	// The abandoned fetch serves the callers that come later.
	close(release)
	for _, a := range []*Auth{eager, lazy} {
		if tok, err := a.Token(t.Context()); err != nil || tok != "tok" {
			t.Fatalf("Token = %q, %v", tok, err)
		}
	}
}

type panicSource struct{ calls int }

func (s *panicSource) Token() (*oauth2.Token, error) {
	if s.calls++; s.calls == 1 {
		panic("broken source")
	}
	return &oauth2.Token{AccessToken: "tok", Expiry: time.Now().Add(time.Hour)}, nil
}

// The fetch runs on its own goroutine, where a panic would end the process
// whatever the caller recovers.
func TestPanickingTokenSource(t *testing.T) {
	a := New(&panicSource{})
	if _, err := a.Token(t.Context()); err == nil || !strings.Contains(err.Error(), "broken source") {
		t.Fatalf("err = %v, want the panic", err)
	}
	if tok, err := a.Token(t.Context()); err != nil || tok != "tok" {
		t.Fatalf("Token after a panic = %q, %v", tok, err)
	}
}
