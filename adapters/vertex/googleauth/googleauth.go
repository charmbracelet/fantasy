// Package googleauth authorizes Vertex AI requests with Google Application
// Default Credentials. It is an optional package: only programs that
// import it pay for golang.org/x/oauth2.
package googleauth

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"

	"charm.land/fantasy/v2/adapters/vertex"
	"charm.land/fantasy/v2/transport"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

// Auth authorizes with access tokens from an oauth2.TokenSource.
type Auth struct {
	// ProjectID is the credentials' project, when they name one. Eager Auth
	// values (Default, New) set it once at construction and never change it
	// afterward. For a Lazy Auth it stays empty: the project id is stored
	// with the resolved credentials instead, so call Project to read it. The
	// field is never written after construction, so reading it concurrently
	// with requests is race-free.
	ProjectID string

	ts oauth2.TokenSource

	lazy     *lazyAuth
	resolved atomic.Pointer[Auth]

	// Neither oauth2 nor the credential search takes a context, so callers
	// share one fetch and each waits under its own.
	token  flight[string]
	source flight[*Auth]
}

// flight runs one blocking fetch at a time for every caller that wants it.
type flight[T any] struct {
	mu  sync.Mutex
	cur *fetch[T]
}

type fetch[T any] struct {
	done chan struct{}
	v    T
	err  error
}

// do returns f's result, joining the fetch in progress if there is one, or
// ctx's error if ctx ends first. An abandoned fetch runs on for the next
// caller, so a stalled server holds one goroutine, not one per request.
func (s *flight[T]) do(ctx context.Context, f func() (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	s.mu.Lock()
	c := s.cur
	if c == nil {
		c = &fetch[T]{done: make(chan struct{})}
		s.cur = c
		go func() {
			defer func() {
				// No caller can recover a panic on this goroutine, which
				// would end the process.
				if r := recover(); r != nil {
					c.err = fmt.Errorf("googleauth: token fetch panicked: %v", r)
				}
				s.mu.Lock()
				s.cur = nil
				s.mu.Unlock()
				close(c.done)
			}()
			c.v, c.err = f()
		}()
	}
	s.mu.Unlock()
	select {
	case <-c.done:
		return c.v, c.err
	case <-ctx.Done():
		return zero, ctx.Err()
	}
}

// lazyAuth holds the refresh context Lazy keeps and the mutex that
// serializes finding default credentials.
type lazyAuth struct {
	mu   sync.Mutex
	ctx  context.Context
	find func(context.Context, ...string) (*google.Credentials, error)
}

var _ transport.Authorizer = (*Auth)(nil)

// Default finds Application Default Credentials (GOOGLE_APPLICATION_CREDENTIALS,
// gcloud's application default login, the metadata server) for the
// cloud-platform scope. ctx is kept for token refreshes, so it must
// outlive the client: not a request context.
func Default(ctx context.Context) (*Auth, error) {
	return newAuth(ctx, google.FindDefaultCredentials)
}

func newAuth(ctx context.Context, find func(context.Context, ...string) (*google.Credentials, error)) (*Auth, error) {
	creds, err := find(ctx, vertex.Scope)
	if err != nil {
		return nil, err
	}
	return &Auth{ProjectID: creds.ProjectID, ts: creds.TokenSource}, nil
}

// Lazy returns an Auth that finds Application Default Credentials on its
// first Token or Authorize call instead of now. Building provider clients
// therefore does not block on ADC (files, gcloud, the metadata server) and
// does not fail before a request is made; a request reports the credential
// error only when it is sent.
//
// ctx is kept for token refreshes, as for Default, so it must outlive the
// client: not a request context. A nil ctx becomes context.Background.
//
// Resolution happens once under a mutex; a failure is not cached, so a
// later call retries. Call Project to read the resolved credentials'
// project id: ProjectID stays empty on a Lazy Auth.
func Lazy(ctx context.Context) *Auth {
	if ctx == nil {
		ctx = context.Background()
	}
	return &Auth{lazy: &lazyAuth{ctx: ctx, find: google.FindDefaultCredentials}}
}

// New authorizes with tokens from ts, cached until they near expiry.
func New(ts oauth2.TokenSource) *Auth { return &Auth{ts: oauth2.ReuseTokenSource(nil, ts)} }

// Project resolves the credentials if needed and returns their project id,
// which may be empty when the credentials do not name one. The id comes
// from the atomically published resolved credentials, never from a write
// to a.ProjectID, so it is safe to call concurrently with Token and
// Authorize. It returns ctx's error as soon as ctx ends.
func (a *Auth) Project(ctx context.Context) (string, error) {
	r, err := a.source.do(ctx, a.resolve)
	if err != nil {
		return "", err
	}
	return r.ProjectID, nil
}

// Token returns a current access token; it is a vertex.TokenFunc. It
// returns ctx's error as soon as ctx ends, even while the credential search
// or the token server is stalled.
func (a *Auth) Token(ctx context.Context) (string, error) {
	return a.token.do(ctx, a.fetchToken)
}

func (a *Auth) fetchToken() (string, error) {
	r, err := a.resolve()
	if err != nil {
		return "", err
	}
	t, err := r.ts.Token()
	if err != nil {
		// The source can fail before usable credentials appear; drop it so
		// the next call finds default credentials again.
		if a.lazy != nil {
			a.resolved.CompareAndSwap(r, nil)
		}
		return "", err
	}
	return t.AccessToken, nil
}

// resolve finds default credentials once and caches them; a failed find
// leaves the Auth unresolved so the next call retries.
func (a *Auth) resolve() (*Auth, error) {
	if a.lazy == nil {
		return a, nil
	}
	if r := a.resolved.Load(); r != nil {
		return r, nil
	}
	l := a.lazy
	l.mu.Lock()
	defer l.mu.Unlock()
	if r := a.resolved.Load(); r != nil {
		return r, nil
	}
	find := l.find
	if find == nil {
		find = google.FindDefaultCredentials
	}
	r, err := newAuth(l.ctx, find)
	if err != nil {
		return nil, err
	}
	// r carries the project id; a.ProjectID is only set by eager
	// construction and must not be written here, or it would race with
	// callers reading the field.
	a.resolved.Store(r)
	return r, nil
}

// Authorize implements transport.Authorizer.
func (a *Auth) Authorize(ctx context.Context, req *http.Request, _ []byte) error {
	t, err := a.Token(ctx)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+t)
	return nil
}
