package googleauth

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

// lazyCreds builds a credentials value with a static token source so tests
// run offline without real GCP credentials.
func lazyCreds(project, token string) *google.Credentials {
	return &google.Credentials{
		ProjectID:   project,
		TokenSource: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: token, Expiry: time.Now().Add(time.Hour)}),
	}
}

// TestLazyDefersFindDefault checks Lazy returns without finding credentials
// and resolves exactly once across Token and Authorize.
func TestLazyDefersFindDefault(t *testing.T) {
	var finds atomic.Int32
	a := Lazy(context.Background())
	a.lazy.find = func(context.Context, ...string) (*google.Credentials, error) {
		finds.Add(1)
		return lazyCreds("proj", "tok"), nil
	}
	if finds.Load() != 0 {
		t.Fatal("Lazy found credentials before Token/Authorize")
	}
	tok, err := a.Token(context.Background())
	if err != nil || tok != "tok" {
		t.Fatalf("Token = %q, %v", tok, err)
	}
	if finds.Load() != 1 {
		t.Fatalf("finds = %d, want 1", finds.Load())
	}
	req, _ := http.NewRequest("POST", "https://aiplatform.googleapis.com/", nil)
	if err := a.Authorize(context.Background(), req, nil); err != nil {
		t.Fatal(err)
	}
	if req.Header.Get("Authorization") != "Bearer tok" {
		t.Fatal(req.Header.Get("Authorization"))
	}
	if finds.Load() != 1 {
		t.Fatalf("finds = %d, want 1 (cached)", finds.Load())
	}
	if a.ProjectID != "proj" {
		t.Fatalf("ProjectID = %q", a.ProjectID)
	}
}

// TestLazyConcurrentResolve checks concurrent first calls resolve once and
// return tokens cleanly (run with -race).
func TestLazyConcurrentResolve(t *testing.T) {
	var finds atomic.Int32
	a := Lazy(context.Background())
	a.lazy.find = func(context.Context, ...string) (*google.Credentials, error) {
		finds.Add(1)
		time.Sleep(10 * time.Millisecond) // widen the resolution window
		return lazyCreds("proj", "tok"), nil
	}
	errs := make(chan error, 64)
	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if tok, err := a.Token(context.Background()); err != nil || tok != "tok" {
				errs <- errors.New("Token failed")
				return
			}
			req, err := http.NewRequest("POST", "https://aiplatform.googleapis.com/", nil)
			if err != nil {
				errs <- err
				return
			}
			if err := a.Authorize(context.Background(), req, nil); err != nil {
				errs <- err
				return
			}
			if req.Header.Get("Authorization") != "Bearer tok" {
				errs <- errors.New("missing token header")
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if finds.Load() != 1 {
		t.Fatalf("finds = %d, want 1", finds.Load())
	}
}

// TestLazyRetriesAfterFailure checks a failed find is not cached: the next
// call retries and succeeds.
func TestLazyRetriesAfterFailure(t *testing.T) {
	var finds atomic.Int32
	var haveCreds atomic.Bool
	a := Lazy(context.Background())
	a.lazy.find = func(context.Context, ...string) (*google.Credentials, error) {
		finds.Add(1)
		if !haveCreds.Load() {
			return nil, errors.New("no credentials yet")
		}
		return lazyCreds("proj", "tok"), nil
	}
	if _, err := a.Token(context.Background()); err == nil {
		t.Fatal("first Token succeeded without credentials")
	}
	if finds.Load() != 1 {
		t.Fatalf("finds after failure = %d, want 1", finds.Load())
	}
	haveCreds.Store(true)
	tok, err := a.Token(context.Background())
	if err != nil || tok != "tok" {
		t.Fatalf("retry Token = %q, %v", tok, err)
	}
	if finds.Load() != 2 {
		t.Fatalf("finds after retry = %d, want 2", finds.Load())
	}
	if _, err := a.Token(context.Background()); err != nil {
		t.Fatal(err)
	}
	if finds.Load() != 2 {
		t.Fatalf("finds after success = %d, want 2 (cached)", finds.Load())
	}
}

// TestLazyProject checks Project resolves on demand and reports the project.
func TestLazyProject(t *testing.T) {
	var finds atomic.Int32
	a := Lazy(context.Background())
	a.lazy.find = func(context.Context, ...string) (*google.Credentials, error) {
		finds.Add(1)
		return lazyCreds("proj", "tok"), nil
	}
	p, err := a.Project(context.Background())
	if err != nil || p != "proj" {
		t.Fatalf("Project = %q, %v", p, err)
	}
	if finds.Load() != 1 {
		t.Fatalf("finds = %d, want 1", finds.Load())
	}
	// Already resolved: no further find.
	if _, err := a.Token(context.Background()); err != nil {
		t.Fatal(err)
	}
	if finds.Load() != 1 {
		t.Fatalf("finds = %d, want 1 (cached)", finds.Load())
	}
}

// TestLazyNilContext checks a nil context falls back to Background.
func TestLazyNilContext(t *testing.T) {
	var gotCtx context.Context
	a := Lazy(nil)
	a.lazy.find = func(ctx context.Context, _ ...string) (*google.Credentials, error) {
		gotCtx = ctx
		return lazyCreds("proj", "tok"), nil
	}
	if _, err := a.Token(context.Background()); err != nil {
		t.Fatal(err)
	}
	if gotCtx == nil {
		t.Fatal("finder received nil context")
	}
}

type failingSource struct{}

func (failingSource) Token() (*oauth2.Token, error) {
	return nil, errors.New("token unavailable")
}

// TestLazyRetriesAfterTokenFailure checks a token error also drops the
// cached source, so the next call finds credentials again.
func TestLazyRetriesAfterTokenFailure(t *testing.T) {
	var finds atomic.Int32
	a := Lazy(context.Background())
	a.lazy.find = func(context.Context, ...string) (*google.Credentials, error) {
		if finds.Add(1) == 1 {
			return &google.Credentials{ProjectID: "p1", TokenSource: failingSource{}}, nil
		}
		return lazyCreds("p2", "tok"), nil
	}
	if _, err := a.Token(context.Background()); err == nil {
		t.Fatal("first Token succeeded with failing source")
	}
	tok, err := a.Token(context.Background())
	if err != nil || tok != "tok" {
		t.Fatalf("retry Token = %q, %v", tok, err)
	}
	if finds.Load() != 2 {
		t.Fatalf("finds = %d, want 2", finds.Load())
	}
}
