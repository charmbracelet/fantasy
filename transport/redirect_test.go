package transport

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// TestRedirectKeepsKeyOnOrigin: Go forwards custom headers such as
// x-api-key on cross-host redirects, so those must not be followed.
func TestRedirectKeepsKeyOnOrigin(t *testing.T) {
	var leaked atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "" {
			leaked.Add(1)
		}
		w.WriteHeader(200)
	}))
	defer other.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/away":
			http.Redirect(w, r, other.URL+"/x", http.StatusTemporaryRedirect)
		case "/here":
			http.Redirect(w, r, "/ok", http.StatusTemporaryRedirect)
		case "/ok":
			w.WriteHeader(200)
		}
	}))
	defer origin.Close()

	for _, tc := range []struct {
		name string
		http *http.Client
	}{
		{"default client", nil},
		{"caller client without CheckRedirect", &http.Client{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &Client{BaseURL: origin.URL, HTTP: tc.http, Auth: Header("X-Api-Key", "secret")}
			if _, err := c.Post(t.Context(), "t", "/away", []byte(`{}`), nil, nil); err == nil {
				t.Error("cross-origin redirect was followed")
			}
			resp, err := c.Post(t.Context(), "t", "/here", []byte(`{}`), nil, nil)
			if err != nil {
				t.Fatalf("same-origin redirect: %v", err)
			}
			resp.Body.Close()
			if tc.http != nil && tc.http.CheckRedirect != nil {
				t.Error("caller client was mutated")
			}
		})
	}
	if n := leaked.Load(); n != 0 {
		t.Fatalf("key reached another host %d times", n)
	}
}
