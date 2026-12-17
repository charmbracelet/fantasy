package transport

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"charm.land/fantasy/v2"
)

func TestPost(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer k" || r.Header.Get("X-App") != "a" || r.URL.Path != "/v1/chat" {
			t.Errorf("bad request: %v %v", r.URL, r.Header)
		}
		if r.Header.Get("X-Fail") != "" {
			w.Header().Set("Retry-After", "2")
			w.Header().Set("X-Request-Id", "req_1")
			w.WriteHeader(http.StatusTooManyRequests)
			w.Write([]byte(`{"error":{"code":"rate_limit_exceeded"}}`))
			return
		}
		w.Write([]byte("ok"))
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL + "/v1/", Header: http.Header{"X-App": {"a"}}, Auth: Bearer("k")}

	resp, err := c.Post(t.Context(), "test", "/chat", []byte(`{}`), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	_, err = c.Post(t.Context(), "test", "/chat", []byte(`{}`), http.Header{"X-Fail": {"1"}}, nil)
	se, ok := errors.AsType[*StatusError](err)
	if !ok {
		t.Fatalf("got %T %v", err, err)
	}
	fe := se.Classify("test", "rate_limit_exceeded", "", nil)
	if fe.Kind != fantasy.ErrRateLimit || fe.RetryAfter != 2*time.Second || fe.RequestID != "req_1" || !fe.Retryable() {
		t.Fatalf("%+v", fe)
	}
	fe = se.Classify("test", "insufficient_quota", "", map[string]fantasy.ErrorKind{"insufficient_quota": fantasy.ErrQuota})
	if fe.Kind != fantasy.ErrQuota || fe.Retryable() {
		t.Fatalf("code should refine kind: %+v", fe)
	}
}

func TestPostCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := (&Client{BaseURL: "http://127.0.0.1:1"}).Post(ctx, "test", "/", nil, nil, nil)
	if fantasy.KindOf(err) != fantasy.ErrCanceled {
		t.Fatalf("got %v", err)
	}
}

func TestRetryAfter(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		h    http.Header
		want time.Duration
	}{
		{http.Header{"Retry-After-Ms": {"1500"}}, 1500 * time.Millisecond},
		{http.Header{"Retry-After": {"3"}}, 3 * time.Second},
		{http.Header{"Retry-After": {now.Add(5 * time.Second).Format(http.TimeFormat)}}, 5 * time.Second},
		{http.Header{"Retry-After": {"soon"}}, 0},
		{http.Header{}, 0},
	} {
		if got := RetryAfter(tc.h, now); got != tc.want {
			t.Errorf("%v: got %v want %v", tc.h, got, tc.want)
		}
	}
}
