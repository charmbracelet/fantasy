// Package googleauth authorizes Vertex AI requests with Google Application
// Default Credentials. It is its own module so only programs that import
// it pay for golang.org/x/oauth2.
package googleauth

import (
	"context"
	"net/http"

	"charm.land/fantasy/v2/adapters/vertex"
	"charm.land/fantasy/v2/transport"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

// Auth authorizes with access tokens from an oauth2.TokenSource.
type Auth struct {
	// ProjectID is the credentials' project, when they name one.
	ProjectID string

	ts oauth2.TokenSource
}

var _ transport.Authorizer = (*Auth)(nil)

// Default finds Application Default Credentials (GOOGLE_APPLICATION_CREDENTIALS,
// gcloud's application default login, the metadata server) for the
// cloud-platform scope. ctx is kept for token refreshes, so it must
// outlive the client: not a request context.
func Default(ctx context.Context) (*Auth, error) {
	creds, err := google.FindDefaultCredentials(ctx, vertex.Scope)
	if err != nil {
		return nil, err
	}
	return &Auth{ProjectID: creds.ProjectID, ts: creds.TokenSource}, nil
}

// New authorizes with tokens from ts, cached until they near expiry.
func New(ts oauth2.TokenSource) *Auth { return &Auth{ts: oauth2.ReuseTokenSource(nil, ts)} }

// Token returns a current access token; it is a vertex.TokenFunc.
func (a *Auth) Token(context.Context) (string, error) {
	t, err := a.ts.Token()
	if err != nil {
		return "", err
	}
	return t.AccessToken, nil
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
